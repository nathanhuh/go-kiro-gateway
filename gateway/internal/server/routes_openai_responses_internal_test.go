package server

import (
	"errors"
	"github.com/chasedputnam/go-kiro-gateway/gateway/internal/streaming"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/chasedputnam/go-kiro-gateway/gateway/internal/truncation"
)

func TestApplyResponsesTruncationRecovery_CustomAndArrayOutputs(t *testing.T) {
	state := truncation.NewState()
	state.SaveToolTruncation("call_function", "read", map[string]any{"reason": "truncated"})
	state.SaveToolTruncation("call_custom", "exec", map[string]any{"reason": "truncated"})
	s := &Server{truncState: state}

	input := []any{
		map[string]any{
			"type":    "function_call_output",
			"call_id": "call_function",
			"output": []any{
				map[string]any{"type": "input_text", "text": "first "},
				map[string]any{"type": "input_text", "text": "result"},
			},
		},
		map[string]any{
			"type":    "custom_tool_call_output",
			"call_id": "call_custom",
			"output":  "custom result",
		},
	}

	got := s.applyResponsesTruncationRecovery(input).([]any)
	functionOutput := got[0].(map[string]any)["output"].(string)
	customOutput := got[1].(map[string]any)["output"].(string)

	if !strings.Contains(functionOutput, truncation.TruncationToolResultNotice) || !strings.Contains(functionOutput, "first result") {
		t.Fatalf("function array output was not preserved with notice: %q", functionOutput)
	}
	if !strings.Contains(customOutput, truncation.TruncationToolResultNotice) || !strings.Contains(customOutput, "custom result") {
		t.Fatalf("custom output was not preserved with notice: %q", customOutput)
	}
}

func TestResponsesNonStreamingUpstreamFailure(t *testing.T) {
	events := make(chan streaming.KiroEvent, 1)
	events <- streaming.KiroEvent{Type: streaming.EventTypeError, Error: errors.New("filtered")}
	close(events)
	rec := httptest.NewRecorder()
	srv := &Server{}
	srv.handleResponsesNonStreaming(rec, events, "test", 0, 0, streaming.StreamOptions{}, nil, nil, time.Now())
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "filtered") {
		t.Fatalf("missing upstream failure: %s", rec.Body.String())
	}
}
