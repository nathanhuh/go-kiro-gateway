package client

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/chasedputnam/go-kiro-gateway/gateway/internal/auth"
	"github.com/chasedputnam/go-kiro-gateway/gateway/internal/config"
)

func testPool(t *testing.T) *auth.AccountPool {
	t.Helper()
	dir := t.TempDir()
	accounts := []map[string]string{}
	for i := 1; i <= 2; i++ {
		path := filepath.Join(dir, fmt.Sprintf("%d.db", i))
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec("CREATE TABLE auth_kv (key TEXT PRIMARY KEY, value TEXT)"); err != nil {
			t.Fatal(err)
		}
		token, _ := json.Marshal(map[string]string{"accessToken": fmt.Sprintf("token%d", i), "refreshToken": "refresh", "expiresAt": time.Now().Add(2 * time.Hour).Format(time.RFC3339)})
		if _, err = db.Exec("INSERT INTO auth_kv VALUES (?,?)", "kirocli:social:token", string(token)); err != nil {
			t.Fatal(err)
		}
		db.Close()
		accounts = append(accounts, map[string]string{"name": fmt.Sprint(i), "db": path, "profile_arn": fmt.Sprintf("profile%d", i)})
	}
	b, _ := json.Marshal(map[string]any{"accounts": accounts})
	path := filepath.Join(dir, "accounts.json")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	p, err := auth.NewAccountPool(&config.Config{AccountsFile: path, Region: "us-east-1"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestPoolQuotaFailoverUsesMatchingProfile(t *testing.T) {
	p := testPool(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		want := fmt.Sprintf("%d", calls)
		if r.Header.Get("Authorization") != "Bearer token"+want || r.Header.Get("x-amzn-codewhisperer-profile-arn") != "profile"+want || body["profileArn"] != "profile"+want {
			t.Errorf("attempt %d had mismatched account: %v", calls, body)
		}
		if calls == 1 {
			w.WriteHeader(429)
			fmt.Fprint(w, `{"reason":"MONTHLY_REQUEST_COUNT"}`)
			return
		}
		w.WriteHeader(200)
	}))
	defer server.Close()
	original := map[string]any{"profileArn": "old"}
	resp, err := NewKiroClient(p, testConfig()).RequestWithRetry(context.Background(), "POST", server.URL, original, false)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || calls != 2 {
		t.Fatalf("status %d, calls %d", resp.StatusCode, calls)
	}
	if original["profileArn"] != "old" {
		t.Fatal("original payload mutated")
	}
}

func TestPoolAllExhaustedReturnsQuotaError(t *testing.T) {
	p := testPool(t)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(429)
		fmt.Fprint(w, `{"reason":"MONTHLY_REQUEST_COUNT"}`)
	}))
	defer server.Close()
	resp, err := NewKiroClient(p, testConfig()).RequestWithRetry(context.Background(), "POST", server.URL, map[string]any{}, false)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]string
	json.NewDecoder(resp.Body).Decode(&body)
	if calls != 2 || resp.StatusCode != 429 || body["reason"] != "MONTHLY_REQUEST_COUNT" {
		t.Fatalf("calls=%d status=%d body=%v", calls, resp.StatusCode, body)
	}
}
