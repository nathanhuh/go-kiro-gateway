// Package converter — OpenAI Responses API adapter.
//
// This file converts OpenAI Responses API requests into the unified internal
// types defined in core.go. The main entry point is ConvertResponsesRequest,
// which handles both string and array `input` fields, maps all supported input
// item types to UnifiedMessage values, and extracts tool definitions and the
// system prompt from `instructions`.
package converter

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/chasedputnam/go-kiro-gateway/gateway/internal/config"
	"github.com/chasedputnam/go-kiro-gateway/gateway/internal/models"
	"github.com/rs/zerolog/log"
)

// ---------------------------------------------------------------------------
// ConvertResponsesResult
// ---------------------------------------------------------------------------

// ConvertResponsesResult holds the output of ConvertResponsesRequest.
type ConvertResponsesResult struct {
	Messages     []UnifiedMessage
	Tools        []UnifiedTool
	SystemPrompt string
}

// ---------------------------------------------------------------------------
// ConvertResponsesRequest — main entry point
// ---------------------------------------------------------------------------

// ConvertResponsesRequest converts an OpenAI Responses API request into
// unified messages, tools, and a system prompt. It handles:
//
//  1. String `input` — treated as a single user message.
//  2. Array `input` — each item is converted by type:
//     - "message"              → user or assistant UnifiedMessage
//     - "function_call"        → assistant message with ToolCalls
//     - "function_call_output" → accumulated and flushed as a user message
//     with ToolResults (same pattern as openai.go)
//  3. `instructions` — used as the system prompt.
//  4. `tools` — converted to UnifiedTool values.
//
// Unknown input item types are skipped with a warning, maintaining forward
// compatibility as the Responses API evolves.
func ConvertResponsesRequest(req models.ResponsesRequest, _ *config.Config) (*ConvertResponsesResult, error) {
	systemPrompt := strings.TrimSpace(req.Instructions)
	messages := convertResponsesInput(req.Input)
	tools := mergeResponsesTools(
		convertResponsesTools(req.Tools),
		convertResponsesAdditionalTools(req.Input),
	)

	return &ConvertResponsesResult{
		Messages:     messages,
		Tools:        tools,
		SystemPrompt: systemPrompt,
	}, nil
}

// ---------------------------------------------------------------------------
// Input conversion
// ---------------------------------------------------------------------------

// convertResponsesInput converts the `input` field (string or []InputItem)
// into a slice of UnifiedMessage values.
func convertResponsesInput(input any) []UnifiedMessage {
	if input == nil {
		return nil
	}

	// String input — single user message.
	if s, ok := input.(string); ok {
		if s == "" {
			return nil
		}
		return []UnifiedMessage{{Role: "user", Content: s}}
	}

	// Array input — may arrive as []any from JSON unmarshalling.
	rawItems, ok := input.([]any)
	if !ok {
		// Try typed slice (e.g. from tests that build the struct directly).
		if typedItems, ok2 := input.([]models.InputItem); ok2 {
			return convertInputItemSlice(typedItems)
		}
		log.Warn().Str("type", typedName(input)).Msg("Responses API: unexpected input type, treating as empty")
		return nil
	}

	// Convert []any → []models.InputItem via JSON round-trip so we normalise
	// the raw unmarshalled map[string]any values into the typed struct.
	items := make([]models.InputItem, 0, len(rawItems))
	for _, raw := range rawItems {
		var item models.InputItem
		b, err := json.Marshal(raw)
		if err != nil {
			log.Warn().Err(err).Msg("Responses API: failed to re-marshal input item, skipping")
			continue
		}
		if err := json.Unmarshal(b, &item); err != nil {
			log.Warn().Err(err).Msg("Responses API: failed to unmarshal input item, skipping")
			continue
		}
		items = append(items, item)
	}
	return convertInputItemSlice(items)
}

// normalizeResponsesToolItems collapses duplicate lifecycle representations
// of the same call. Codex may retain both response.output_item.* and the copy
// inside response.completed when their item IDs differ. Kiro requires exactly
// one tool use and one matching result per toolUseId.
func normalizeResponsesToolItems(items []models.InputItem) []models.InputItem {
	if len(items) == 0 {
		return nil
	}

	normalized := make([]models.InputItem, 0, len(items))
	callIndexes := make(map[string]int)
	outputIndexes := make(map[string]int)

	for _, item := range items {
		switch item.Type {
		case "function_call", "custom_tool_call":
			key := item.CallID
			if key == "" {
				key = item.ID
			}
			if key != "" {
				if index, exists := callIndexes[key]; exists {
					existing := normalized[index]
					if responsesToolCallPayloadEmpty(existing) && !responsesToolCallPayloadEmpty(item) {
						normalized[index] = item
					}
					continue
				}
				callIndexes[key] = len(normalized)
			}

		case "function_call_output", "custom_tool_call_output":
			if item.CallID != "" {
				if index, exists := outputIndexes[item.CallID]; exists {
					existing := normalized[index]
					// Merging flattens text; keep image blocks from one copy
					// (duplicates carry the same images) so they still reach Kiro.
					images := responsesImageBlocks(existing.Output)
					if len(images) == 0 {
						images = responsesImageBlocks(item.Output)
					}
					merged := mergeResponsesToolOutputs(existing.Output, item.Output)
					if len(images) > 0 {
						existing.Output = append([]any{map[string]any{"type": "input_text", "text": merged}}, images...)
					} else {
						existing.Output = merged
					}
					normalized[index] = existing
					continue
				}
				outputIndexes[item.CallID] = len(normalized)
			}
		}

		normalized = append(normalized, item)
	}
	return normalized
}

func responsesToolCallPayloadEmpty(item models.InputItem) bool {
	if item.Type == "custom_tool_call" {
		return item.Input == ""
	}
	return item.Arguments == ""
}

func mergeResponsesToolOutputs(left, right any) string {
	leftText := extractTextFromAny(left)
	rightText := extractTextFromAny(right)
	switch {
	case leftText == "":
		return rightText
	case rightText == "" || rightText == leftText:
		return leftText
	default:
		return leftText + "\n\n" + rightText
	}
}

// convertInputItemSlice converts a typed slice of InputItem values using the
// same pending-tool-results flush loop pattern as openai.go.
func convertInputItemSlice(items []models.InputItem) []UnifiedMessage {
	items = normalizeResponsesToolItems(items)

	var (
		processed          []UnifiedMessage
		pendingToolResults []map[string]any
		pendingToolImages  []UnifiedImage
	)

	flushPending := func() {
		if len(pendingToolResults) == 0 {
			return
		}
		um := UnifiedMessage{
			Role:        "user",
			Content:     "",
			ToolResults: pendingToolResults,
		}
		if len(pendingToolImages) > 0 {
			um.Images = pendingToolImages
		}
		processed = append(processed, um)
		pendingToolResults = nil
		pendingToolImages = nil
	}

	for _, item := range items {
		switch item.Type {
		case "function_call_output", "custom_tool_call_output":
			// Tool result — accumulate until the next non-tool-result item.
			content := extractTextFromAny(item.Output)
			if content == "" {
				content = "(empty result)"
			}
			tr := map[string]any{
				"type":        "tool_result",
				"tool_use_id": item.CallID,
				"content":     content,
			}
			pendingToolResults = append(pendingToolResults, tr)
			// Tools such as view_image return images inside the output
			// array. Kiro carries them on the user message with the results.
			pendingToolImages = append(pendingToolImages, extractResponsesImages(item.Output)...)

		case "function_call", "custom_tool_call":
			// Assistant tool call from history — flush pending tool results first.
			flushPending()
			toolUseID := item.CallID
			if toolUseID == "" {
				toolUseID = item.ID
			}
			arguments := item.Arguments
			if item.Type == "custom_tool_call" {
				wrapped, _ := json.Marshal(map[string]any{"input": item.Input})
				arguments = string(wrapped)
			}
			tcMap := map[string]any{
				"id":   toolUseID,
				"type": "function",
				"function": map[string]any{
					"name":      ResponsesFlatToolName(item.Namespace, item.Name),
					"arguments": arguments,
				},
			}
			processed = append(processed, UnifiedMessage{
				Role:      "assistant",
				Content:   "",
				ToolCalls: []map[string]any{tcMap},
			})

		case "message":
			// Conversational turn — flush any pending tool results first.
			flushPending()
			um := convertResponsesMessageItem(item)
			processed = append(processed, um)

		case "additional_tools":
			// Metadata only. Tool definitions are extracted separately by
			// convertResponsesAdditionalTools and are not conversation messages.

		default:
			// Unknown item type — skip with a warning for forward compatibility.
			log.Warn().Str("type", item.Type).Msg("Responses API: unsupported input item type, skipping")
		}
	}

	// Flush any trailing tool results.
	flushPending()

	return processed
}

// convertResponsesMessageItem converts a single "message" InputItem to a
// UnifiedMessage.
func convertResponsesMessageItem(item models.InputItem) UnifiedMessage {
	role := item.Role
	if role == "" {
		role = "user"
	}

	um := UnifiedMessage{Role: role}

	if item.Content == nil {
		return um
	}

	// String content.
	if s, ok := item.Content.(string); ok {
		um.Content = s
		return um
	}

	// Array content — may be []any from JSON or []models.ContentBlock directly.
	var blocks []models.ContentBlock
	switch v := item.Content.(type) {
	case []any:
		for _, raw := range v {
			var cb models.ContentBlock
			b, err := json.Marshal(raw)
			if err != nil {
				continue
			}
			if err := json.Unmarshal(b, &cb); err != nil {
				continue
			}
			blocks = append(blocks, cb)
		}
	case []models.ContentBlock:
		blocks = v
	}

	var textParts []string
	for _, cb := range blocks {
		switch cb.Type {
		case "input_text", "output_text":
			if cb.Text != "" {
				textParts = append(textParts, cb.Text)
			}
		case "input_image":
			if cb.ImageURL != nil && cb.ImageURL.URL != "" {
				if img := responsesImageFromURL(cb.ImageURL.URL); img != nil {
					um.Images = append(um.Images, *img)
				}
			}
		default:
			// Unknown content block type — skip.
			log.Warn().Str("type", cb.Type).Msg("Responses API: unsupported content block type, skipping")
		}
	}

	um.Content = strings.Join(textParts, "\n")
	return um
}

// ---------------------------------------------------------------------------
// Tool conversion
// ---------------------------------------------------------------------------

// convertResponsesAdditionalTools extracts Codex's per-request tool inventory
// from input items of type "additional_tools".
func convertResponsesAdditionalTools(input any) []UnifiedTool {
	var definitions []models.ResponsesTool

	switch items := input.(type) {
	case []models.InputItem:
		for _, item := range items {
			if item.Type == "additional_tools" {
				definitions = append(definitions, item.Tools...)
			}
		}
	case []any:
		for _, raw := range items {
			b, err := json.Marshal(raw)
			if err != nil {
				continue
			}
			var item models.InputItem
			if err := json.Unmarshal(b, &item); err != nil {
				continue
			}
			if item.Type == "additional_tools" {
				definitions = append(definitions, item.Tools...)
			}
		}
	}

	return convertResponsesTools(definitions)
}

// convertResponsesTools converts Responses API tool definitions to the
// unified format. Namespace entries are containers and are recursively
// flattened because Kiro's tool protocol has no namespace wrapper.
func convertResponsesTools(tools []models.ResponsesTool) []UnifiedTool {
	if len(tools) == 0 {
		return nil
	}

	var out []UnifiedTool
	var appendTool func(models.ResponsesTool, string)
	appendTool = func(t models.ResponsesTool, namespace string) {
		switch t.Type {
		case "namespace":
			// Codex routes namespaced calls (for example MCP tools) by the
			// namespace plus the child name, so record it on each child.
			// "functions" is the Responses default namespace; calls to its
			// tools come back without a namespace, so keep them top-level.
			childNamespace := t.Name
			if childNamespace == defaultResponsesNamespace {
				childNamespace = namespace
			}
			for _, child := range t.Tools {
				appendTool(child, childNamespace)
			}

		case "function":
			schema := t.Parameters
			if schema == nil {
				schema = map[string]any{}
			}
			out = append(out, UnifiedTool{
				Name:        ResponsesFlatToolName(namespace, t.Name),
				Description: t.Description,
				InputSchema: schema,
				ClientName:  t.Name,
				Namespace:   namespace,
			})

		case "custom":
			// Kiro only accepts JSON-schema tools. Wrap the free-form custom
			// input in one string property, then unwrap it again when emitting
			// Responses custom_tool_call events.
			out = append(out, UnifiedTool{
				Name:        ResponsesFlatToolName(namespace, t.Name),
				Description: t.Description,
				Kind:        "custom",
				ClientName:  t.Name,
				Namespace:   namespace,
				InputSchema: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"input": map[string]any{
							"type":        "string",
							"description": "Raw free-form input for this custom tool.",
						},
					},
					"required":             []string{"input"},
					"additionalProperties": false,
				},
			})

		default:
			log.Warn().Str("type", t.Type).Msg("Responses API: unsupported tool type, skipping")
		}
	}

	for _, tool := range tools {
		appendTool(tool, "")
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// mergeResponsesTools combines top-level and additional tool inventories while
// retaining the first definition for each client-visible tool name.
func mergeResponsesTools(groups ...[]UnifiedTool) []UnifiedTool {
	seen := make(map[string]struct{})
	var out []UnifiedTool
	for _, group := range groups {
		for _, tool := range group {
			if tool.Name == "" {
				log.Warn().Msg("Responses API: tool with empty name, skipping")
				continue
			}
			if _, exists := seen[tool.Name]; exists {
				continue
			}
			seen[tool.Name] = struct{}{}
			out = append(out, tool)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

// defaultResponsesNamespace is the implicit namespace of plain function tools.
const defaultResponsesNamespace = "functions"

// responsesImageFromURL converts a data URI into a Kiro image. URL images
// are not supported by Kiro and are skipped by extractOpenAIImageURL.
func responsesImageFromURL(url string) *UnifiedImage {
	return extractOpenAIImageURL(map[string]any{"image_url": map[string]any{"url": url}})
}

// responsesImageBlocks returns the input_image blocks in a tool output.
func responsesImageBlocks(output any) []any {
	blocks, ok := output.([]any)
	if !ok {
		return nil
	}
	var images []any
	for _, raw := range blocks {
		if m, ok := raw.(map[string]any); ok && m["type"] == "input_image" {
			images = append(images, m)
		}
	}
	return images
}

// extractResponsesImages extracts images from a Responses tool output array.
// image_url may be a data URI string or an object with a url field.
func extractResponsesImages(output any) []UnifiedImage {
	var images []UnifiedImage
	for _, raw := range responsesImageBlocks(output) {
		m := raw.(map[string]any)
		var url string
		switch v := m["image_url"].(type) {
		case string:
			url = v
		case map[string]any:
			url, _ = v["url"].(string)
		}
		if img := responsesImageFromURL(url); img != nil {
			images = append(images, *img)
		}
	}
	return images
}

// maxKiroToolNameLength is Kiro's tool-name limit (see validateToolNames).
const maxKiroToolNameLength = 64

// ResponsesFlatToolName returns the unique flat name sent to Kiro for a
// Responses tool. Top-level tools keep their name. Namespaced tools are
// qualified as namespace__name, the same form Codex uses for flat MCP tool
// names, so tools that share a child name in different namespaces stay
// distinct. Names over Kiro's limit are shortened with a stable hash suffix.
func ResponsesFlatToolName(namespace, name string) string {
	if namespace == "" || namespace == defaultResponsesNamespace {
		return name
	}
	flat := namespace + "__" + name
	if strings.HasSuffix(namespace, "__") {
		flat = namespace + name
	}
	if len(flat) <= maxKiroToolNameLength {
		return flat
	}
	sum := sha256.Sum256([]byte(flat))
	suffix := "_" + hex.EncodeToString(sum[:])[:8]
	return flat[:maxKiroToolNameLength-len(suffix)] + suffix
}

// ResponsesToolNames maps each flat Kiro tool name to the client-visible
// Responses identity that must be restored on emitted tool calls.
func ResponsesToolNames(tools []UnifiedTool) map[string]models.ResponsesToolName {
	names := make(map[string]models.ResponsesToolName, len(tools))
	for _, tool := range tools {
		clientName := tool.ClientName
		if clientName == "" {
			clientName = tool.Name
		}
		names[tool.Name] = models.ResponsesToolName{Name: clientName, Namespace: tool.Namespace}
	}
	return names
}

// typedName returns a human-readable type name for unknown input values,
// used in warning messages.
func typedName(v any) string {
	if v == nil {
		return "nil"
	}
	switch v.(type) {
	case string:
		return "string"
	case []any:
		return "[]any"
	case map[string]any:
		return "map[string]any"
	default:
		return "unknown"
	}
}
