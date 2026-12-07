package anthropicproxy

import (
	"context"
	"encoding/json"

	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/ai"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const requestBody = `{"model":"claude-sonnet-4-6","stream":false,"temperature":0,"max_tokens":100,"messages":[{"role":"system","content":"instructions"},{"role":"user","content":"review"}],"response_format":{"type":"json_schema","json_schema":{"name":"review","strict":true,"schema":{"type":"object","properties":{"minimum":{"type":"integer","minimum":1},"items":{"type":"array","minItems":1,"maxItems":2}},"required":["minimum"]}}}}`

func TestTranslationAndUsage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != "fake-secret" || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Authorization") != "" {
			t.Error("invalid upstream headers")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body["system"] != "instructions" || body["temperature"] != nil {
			t.Errorf("unexpected body: %v", body)
		}
		config, ok := body["output_config"].(map[string]any)
		if !ok {
			t.Error("missing output config")
			return
		}
		format, ok := config["format"].(map[string]any)
		if !ok {
			t.Error("missing format")
			return
		}
		schema, ok := format["schema"].(map[string]any)
		if !ok {
			t.Error("missing schema")
			return
		}
		props, ok := schema["properties"].(map[string]any)
		if !ok {
			t.Error("missing properties")
			return
		}
		minimum := object(t, props["minimum"])
		items := object(t, props["items"])
		if minimum["minimum"] != nil || minimum["description"] == nil || items["minItems"] != float64(1) || items["maxItems"] != nil {
			t.Errorf("incorrect schema: %v", schema)
		}
		_, _ = io.WriteString(w, `{"content":[{"type":"text","text":"{\"minimum\":1}"}],"stop_reason":"end_turn","usage":{"input_tokens":10,"cache_read_input_tokens":3,"cache_creation_input_tokens":2,"output_tokens":4}}`)
	}))
	defer upstream.Close()
	h := newHandler(upstream.URL, upstream.Client())
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/chat/completions", strings.NewReader(requestBody))
	req.Header.Set("Authorization", "Bearer fake-secret")
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != 200 {
		t.Fatalf("status %d: %s", res.Code, res.Body.String())
	}
	var got struct {
		Choices []struct {
			Finish  string `json:"finish_reason"`
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Prompt int `json:"prompt_tokens"`
			Total  int `json:"total_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Choices[0].Finish != "stop" || got.Choices[0].Message.Content != `{"minimum":1}` || got.Usage.Prompt != 15 || got.Usage.Total != 19 {
		t.Fatalf("unexpected response: %s", res.Body.String())
	}
}

func TestRejectsUnsafeRequestsAndErrors(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "3")
		w.WriteHeader(400)
		_, _ = io.WriteString(w, `{"error":{"message":"fake-secret exceeds context window"}}`)
	}))
	defer upstream.Close()
	h := newHandler(upstream.URL, upstream.Client())
	for _, tc := range []struct {
		auth, body string
		status     int
	}{{"", requestBody, 401}, {"Bearer fake-secret", strings.Replace(requestBody, `"stream":false`, `"stream":true`, 1), 400}, {"Bearer fake-secret", requestBody, 400}} {
		req := httptest.NewRequestWithContext(t.Context(), "POST", "/v1/chat/completions", strings.NewReader(tc.body))
		req.Header.Set("Authorization", tc.auth)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != tc.status || strings.Contains(res.Body.String(), "fake-secret") {
			t.Fatalf("unsafe response: %d %s", res.Code, res.Body.String())
		}
		if tc.auth != "" && tc.body == requestBody && (!strings.Contains(res.Body.String(), "context_length_exceeded") || res.Header().Get("Retry-After") != "3") {
			t.Fatal(res.Body.String())
		}
	}
}

func TestReviewSchemaAndClientValidation(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var input map[string]any
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Error(err)
			return
		}
		format := object(t, object(t, input["output_config"])["format"])
		schema := object(t, format["schema"])
		if schema["$defs"] == nil || schema["required"] == nil {
			t.Error("review schema missing definitions or required fields")
		}
		_, _ = io.WriteString(w, `{"content":[{"type":"thinking","thinking":"private"},{"type":"redacted_thinking","data":"opaque"},{"type":"text","text":"{\"checkedBlockIds\":[],\"findings\":[],\"strengths\":[],\"unconfirmedDependencies\":[]}"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":3}}`)
	}))
	defer upstream.Close()
	proxy := httptest.NewServer(newHandler(upstream.URL, upstream.Client()))
	defer proxy.Close()
	provider := config.ProviderSnapshot{Name: "fixture", Profile: config.Profile{BaseURL: proxy.URL, Model: "fixture", ResponseFormat: "json_schema", TimeoutSeconds: 5}}
	result, err := ai.Complete(context.Background(), provider, "fake-secret", ai.Request{Schema: review.ResponseSchema(), MaximumOutputTokens: 1024, SystemPrompt: "system", UserPrompt: "user"})
	if err != nil || result.FinishReason != "stop" || strings.Contains(result.RawResponse, "fake-secret") {
		t.Fatalf("completion: %+v %v", result, err)
	}
}

func object(t *testing.T, value any) map[string]any {
	t.Helper()
	result, ok := value.(map[string]any)
	if !ok {
		t.Error("expected object")
		return map[string]any{}
	}
	return result
}
