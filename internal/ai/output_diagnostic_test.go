package ai

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestReviewOutputDiagnostics(t *testing.T) {
	const private = "private-sentinel-output"
	for _, tc := range []struct {
		name, content string
		want          []string
		schemaError   bool
	}{
		{"placeholder", `{"checkedBlockIds":["b1"],"strengths":[],"unconfirmedDependencies":[],"findings":[{"blockId":"b1","ruleId":"","invariantId":"","severity":"Warning","title":"","message":"","confidence":1,"evidence":[{"blockId":"b1","revision":"head","startLine":0,"endLine":0,"quote":""}],"requiredSymbolIds":[],"graphEdgeIds":[]}]}`, []string{"/findings/0/title minLength", "/findings/0/evidence/0/startLine minimum"}, true},
		{"alternate evidence", `{"checkedBlockIds":["b1"],"findings":[],"unconfirmedDependencies":[],"strengths":[{"blockId":"b1","title":"ok","message":"ok","evidence":[{"private-sentinel-output":"private-sentinel-output","filePath":"a.go","line":1,"text":"private-sentinel-output"}]}]}`, []string{"/strengths/0 required", "/strengths/0/evidence/0 required", "/strengths/0/evidence/0 additionalProperties", "blockId", "ruleId"}, true},
		{"syntax", `{"checkedBlockIds":["private-sentinel-output" unsafe`, []string{"not valid JSON"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": tc.content}, "finish_reason": "stop"}}})
			}))
			defer server.Close()
			input := request()
			input.Schema = review.ResponseSchema()
			_, err := Complete(t.Context(), provider(server.URL, false), "", input)
			var providerErr *Error
			var schemaErr *jsonschema.ValidationError
			if !errors.As(err, &providerErr) || providerErr.Code != "invalid_output" {
				t.Fatalf("unexpected error: %v", err)
			}
			for _, part := range tc.want {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("missing %q in %v", part, err)
				}
			}
			if strings.Contains(err.Error(), private) || len(err.Error()) > 1600 {
				t.Fatal("diagnostic contains output data or is too long")
			}
			if errors.As(err, &schemaErr) != tc.schemaError {
				t.Error("schema failure lost its typed cause")
			}
		})
	}
}

func TestReviewDiagnosticOmitsArbitraryPropertyPath(t *testing.T) {
	const private = "private-sentinel-output"
	schema := json.RawMessage(`{"type":"object","properties":{"details":{"type":"object","additionalProperties":{"type":"integer"}}}}`)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": `{"details":{"private-sentinel-output":"private-sentinel-output"}}`}, "finish_reason": "stop"}}})
	}))
	defer server.Close()
	input := request()
	input.Schema = schema
	_, err := Complete(t.Context(), provider(server.URL, false), "", input)
	if err == nil || !strings.Contains(err.Error(), "/details type") || strings.Contains(err.Error(), private) {
		t.Fatalf("expected a safe diagnostic: %v", err)
	}
}
