package ai

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
)

func anthropicEndpoint(base string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("invalid endpoint")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(u.Path, "/v1/messages") {
		if !strings.HasSuffix(u.Path, "/v1") {
			u.Path += "/v1"
		}
		u.Path += "/messages"
	}
	return u.String(), nil
}

func parseAnthropic(data []byte) (string, string, Usage, error) {
	var value struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Stop  string          `json:"stop_reason"`
		Error json.RawMessage `json:"error"`
		Usage *struct {
			Input    *int `json:"input_tokens"`
			Output   *int `json:"output_tokens"`
			Read     *int `json:"cache_read_input_tokens"`
			Creation *int `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	}
	if json.Unmarshal(data, &value) != nil {
		return "", "", Usage{}, errors.New("invalid response")
	}
	var usage Usage
	if value.Usage != nil {
		usage.InputTokens = value.Usage.Input
		usage.OutputTokens = value.Usage.Output
		if usage.InputTokens != nil {
			n := *usage.InputTokens
			if value.Usage.Read != nil {
				n += *value.Usage.Read
			}
			if value.Usage.Creation != nil {
				n += *value.Usage.Creation
			}
			usage.InputTokens = &n
			if usage.OutputTokens != nil {
				total := n + *usage.OutputTokens
				usage.TotalTokens = &total
			}
		}
	}
	if len(value.Error) > 0 && string(value.Error) != "null" {
		return "", "", usage, errors.New("provider error")
	}
	finish := ""
	switch value.Stop {
	case "end_turn":
		finish = "stop"
	case "max_tokens", "stop_sequence", "tool_use", "pause_turn", "refusal", "model_context_window_exceeded":
		finish = value.Stop
	}
	var text strings.Builder
	for _, block := range value.Content {
		switch block.Type {
		case "text":
			text.WriteString(block.Text)
		case "thinking", "redacted_thinking":
		default:
			return text.String(), finish, usage, errors.New("unsupported block")
		}
	}
	return text.String(), finish, usage, nil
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
