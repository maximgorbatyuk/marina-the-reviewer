// Package anthropicproxy adapts strict review completions to Anthropic Messages.
package anthropicproxy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/redact"
)

const maxBody = 64 << 20

// Handler returns a handler for the fixed Anthropic Messages endpoint.
func Handler() http.Handler {
	return newHandler("https://api.anthropic.com/v1/messages", &http.Client{Timeout: 55 * time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }})
}

type request struct {
	Model               string `json:"model"`
	Stream              bool   `json:"stream"`
	MaxTokens           int    `json:"max_tokens"`
	MaxCompletionTokens int    `json:"max_completion_tokens"`
	Messages            []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages"`
	ResponseFormat struct {
		Type       string `json:"type"`
		JSONSchema struct {
			Strict bool           `json:"strict"`
			Schema map[string]any `json:"schema"`
		} `json:"json_schema"`
	} `json:"response_format"`
}

func newHandler(endpoint string, client *http.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		auth := r.Header.Get("Authorization")
		parts := strings.Fields(auth)
		if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") || parts[1] == "" || strings.ContainsAny(parts[1], "\r\n") {
			writeError(w, 401, "authentication required")
			return
		}
		data, err := io.ReadAll(io.LimitReader(r.Body, maxBody+1))
		if err != nil || len(data) > maxBody {
			writeError(w, 400, "invalid request")
			return
		}
		var input request
		if json.Unmarshal(data, &input) != nil || input.Model == "" || input.Stream || input.ResponseFormat.Type != "json_schema" || !input.ResponseFormat.JSONSchema.Strict || input.ResponseFormat.JSONSchema.Schema == nil || (input.MaxTokens > 0 && input.MaxCompletionTokens > 0) {
			writeError(w, 400, "unsupported request")
			return
		}
		tokens := input.MaxTokens
		if tokens == 0 {
			tokens = input.MaxCompletionTokens
		}
		if tokens < 1 {
			writeError(w, 400, "invalid token limit")
			return
		}
		var system []string
		var messages []map[string]string
		for _, m := range input.Messages {
			switch m.Role {
			case "system":
				system = append(system, m.Content)
			case "user", "assistant":
				messages = append(messages, map[string]string{"role": m.Role, "content": m.Content})
			default:
				writeError(w, 400, "unsupported message role")
				return
			}
		}
		if len(messages) == 0 {
			writeError(w, 400, "messages required")
			return
		}
		transformSchema(input.ResponseFormat.JSONSchema.Schema)
		body := map[string]any{"model": input.Model, "max_tokens": tokens, "messages": messages, "output_config": map[string]any{"format": map[string]any{"type": "json_schema", "schema": input.ResponseFormat.JSONSchema.Schema}}}
		if len(system) > 0 {
			body["system"] = strings.Join(system, "\n\n")
		}
		encoded, err := json.Marshal(body)
		if err != nil {
			writeError(w, 400, "invalid request")
			return
		}
		upstream, err := http.NewRequestWithContext(r.Context(), http.MethodPost, endpoint, bytes.NewReader(encoded))
		if err != nil {
			writeError(w, 502, "upstream unavailable")
			return
		}
		upstream.Header.Set("Content-Type", "application/json")
		upstream.Header.Set("x-api-key", parts[1])
		upstream.Header.Set("anthropic-version", "2023-06-01")
		response, err := client.Do(upstream)
		if err != nil {
			writeError(w, 502, "upstream unavailable")
			return
		}
		defer func() { _ = response.Body.Close() }()
		responseBody, err := io.ReadAll(io.LimitReader(response.Body, maxBody+1))
		if err != nil || len(responseBody) > maxBody {
			writeError(w, 502, "invalid upstream response")
			return
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			if retry := response.Header.Get("Retry-After"); safeRetryAfter(retry) {
				w.Header().Set("Retry-After", retry)
			}
			message := "upstream request failed"
			lower := strings.ToLower(string(responseBody))
			if strings.Contains(lower, "context window") || strings.Contains(lower, "context_length") || strings.Contains(lower, "maximum context") ||
				(response.StatusCode == http.StatusBadRequest && isPromptTooLong(responseBody)) {
				message = "context_length_exceeded"
			}
			writeError(w, response.StatusCode, message)
			return
		}
		var result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			Stop  string `json:"stop_reason"`
			Usage *struct {
				Input    int `json:"input_tokens"`
				Output   int `json:"output_tokens"`
				Read     int `json:"cache_read_input_tokens"`
				Creation int `json:"cache_creation_input_tokens"`
			} `json:"usage"`
		}
		if json.Unmarshal(responseBody, &result) != nil {
			writeError(w, 502, "invalid upstream response")
			return
		}
		output := map[string]any{}
		if result.Usage != nil {
			prompt := result.Usage.Input + result.Usage.Read + result.Usage.Creation
			output["usage"] = map[string]int{"prompt_tokens": prompt, "completion_tokens": result.Usage.Output, "total_tokens": prompt + result.Usage.Output}
		}
		finish := ""
		switch result.Stop {
		case "end_turn":
			finish = "stop"
		case "max_tokens":
			finish = "length"
		case "refusal":
			finish = "refusal"
		case "model_context_window_exceeded":
			output["error"] = map[string]string{"message": "context_length_exceeded"}
			writeJSON(w, http.StatusBadRequest, output)
			return
		default:
			writeError(w, 502, "unsupported upstream stop reason")
			return
		}
		var content strings.Builder
		for _, block := range result.Content {
			switch block.Type {
			case "text":
				content.WriteString(block.Text)
			case "thinking", "redacted_thinking":
			default:
				writeError(w, 502, "unsupported upstream content")
				return
			}
		}
		text := redact.Text(content.String(), map[string]string{"anthropic": parts[1]})
		output["choices"] = []any{map[string]any{"message": map[string]string{"content": text}, "finish_reason": finish}}
		writeJSON(w, http.StatusOK, output)
	})
}

func isPromptTooLong(body []byte) bool {
	var failure struct {
		Error struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"error"`
	}
	return json.Unmarshal(body, &failure) == nil && failure.Error.Type == "invalid_request_error" &&
		strings.HasPrefix(strings.ToLower(failure.Error.Message), "prompt is too long")
}

func safeRetryAfter(s string) bool {
	if s == "" {
		return false
	}
	n, err := strconv.Atoi(s)
	if err == nil {
		return n >= 0 && n <= 86400
	}
	_, err = http.ParseTime(s)
	return err == nil
}
func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]any{"error": map[string]string{"message": message}})
}

func writeJSON(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func transformSchema(schema map[string]any) {
	var constraints []string
	for _, key := range []string{"minLength", "maxLength", "minimum", "maximum", "maxItems"} {
		if value, ok := schema[key]; ok {
			constraints = append(constraints, fmt.Sprintf("%s: %v", key, value))
			delete(schema, key)
		}
	}
	if len(constraints) > 0 {
		description, _ := schema["description"].(string)
		if description != "" {
			description += " "
		}
		schema["description"] = description + "Constraints: " + strings.Join(constraints, ", ") + "."
	}
	for _, key := range []string{"properties", "$defs", "definitions", "patternProperties"} {
		if object, ok := schema[key].(map[string]any); ok {
			for _, value := range object {
				if child, ok := value.(map[string]any); ok {
					transformSchema(child)
				}
			}
		}
	}
	for _, key := range []string{"items", "additionalProperties", "not", "if", "then", "else"} {
		if child, ok := schema[key].(map[string]any); ok {
			transformSchema(child)
		}
	}
	for _, key := range []string{"allOf", "anyOf", "oneOf", "prefixItems"} {
		if children, ok := schema[key].([]any); ok {
			for _, value := range children {
				if child, ok := value.(map[string]any); ok {
					transformSchema(child)
				}
			}
		}
	}
}
