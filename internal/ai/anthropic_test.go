package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
)

func TestAnthropicCompleteUsesMessages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("x-api-key") != "test-key" || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Authorization") != "" {
			t.Errorf("wrong request: %s %#v", r.URL.Path, r.Header)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if body["temperature"] != nil || body["output_config"] == nil {
			t.Errorf("wrong body: %v", body)
		}
		_, _ = w.Write([]byte(`{"content":[{"type":"thinking","thinking":"hidden"},{"type":"text","text":"{\"ok\":true}"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":3}}`))
	}))
	defer server.Close()
	p := config.ProviderSnapshot{Profile: config.Profile{Backend: "anthropic", BaseURL: server.URL, Model: "test", ContextLength: 4096, ResponseFormat: "json_schema"}}
	result, err := Complete(context.Background(), p, "test-key", Request{Schema: json.RawMessage(`{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`), MaximumOutputTokens: 100})
	if err != nil || string(result.Output) != `{"ok":true}` {
		t.Fatalf("result %s, error %v", result.Output, err)
	}
}

func TestAnthropicFinishReasonsAndUsage(t *testing.T) {
	for _, tc := range []struct{ reason, code, finish string }{{"max_tokens", "output_truncated", "max_tokens"}, {"refusal", "refused", "refusal"}, {"model_context_window_exceeded", "context_overflow", "model_context_window_exceeded"}, {"pause_turn", "invalid_output", "pause_turn"}, {"test-key", "invalid_output", ""}} {
		t.Run(tc.reason, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, _ = fmt.Fprintf(w, `{"content":[{"type":"text","text":"{}"}],"stop_reason":%q,"usage":{"input_tokens":2,"output_tokens":3,"cache_read_input_tokens":4,"cache_creation_input_tokens":5}}`, tc.reason)
			}))
			defer server.Close()
			p := config.ProviderSnapshot{Profile: config.Profile{Backend: "anthropic", BaseURL: server.URL, Model: "test", ContextLength: 4096, ResponseFormat: "json_schema"}}
			result, err := Complete(context.Background(), p, "test-key", Request{Schema: json.RawMessage(`{"type":"object"}`), MaximumOutputTokens: 100})
			var e *Error
			if !errors.As(err, &e) || e.Code != tc.code || result.FinishReason != tc.finish || result.Usage.InputTokens == nil || *result.Usage.InputTokens != 11 || result.Usage.TotalTokens == nil || *result.Usage.TotalTokens != 14 {
				t.Fatalf("error %v finish %q usage %+v", err, result.FinishReason, result.Usage)
			}
		})
	}
}

func TestAnthropicUsageGroupsMessagesEndpointWithAPIRoot(t *testing.T) {
	for _, tc := range []struct{ backend, path, root, name string }{
		{"anthropic", "/v1", "/v1", "Anthropic"},
		{"anthropic", "/v1/messages", "/v1", "Anthropic"},
		{"openai-compatible", "/v1/messages", "/v1/messages/v1", "https://api.anthropic.com/v1/messages/v1"},
	} {
		provider := config.ProviderSnapshot{Profile: config.Profile{Backend: tc.backend, BaseURL: "https://api.anthropic.com" + tc.path}}
		meta := usageMetadata(provider, "")
		if meta.ProviderID != "https://api.anthropic.com"+tc.root || meta.Provider != tc.name {
			t.Errorf("unexpected usage metadata for %s %s: %+v", tc.backend, tc.path, meta)
		}
	}
}
