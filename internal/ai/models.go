package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
)

// ListModels returns the provider catalogue without sending source code for inference.
func ListModels(ctx context.Context, provider config.ProviderSnapshot, token string) ([]string, error) {
	nativeAnthropic := provider.Profile.Backend == "anthropic"
	endpoint, err := chatEndpoint(provider.Profile.BaseURL)
	if err != nil {
		return nil, &Error{Code: "configuration", Message: "invalid provider URL"}
	}
	endpoint = strings.TrimSuffix(endpoint, "/chat/completions") + "/models"
	if nativeAnthropic {
		endpoint, err = anthropicEndpoint(provider.Profile.BaseURL)
		if err != nil {
			return nil, &Error{Code: "configuration", Message: "invalid provider URL"}
		}
		endpoint = strings.TrimSuffix(endpoint, "/messages") + "/models"
	}
	timeout := 20 * time.Second
	if seconds := provider.Profile.TimeoutSeconds; seconds > 0 && time.Duration(seconds)*time.Second < timeout {
		timeout = time.Duration(seconds) * time.Second
	}
	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	models := []string{}
	cursors := map[string]bool{}
	cursor := ""
	for {
		pageURL := endpoint
		if cursor != "" {
			u, err := url.Parse(endpoint)
			if err != nil {
				return nil, &Error{Code: "configuration", Message: "invalid provider URL"}
			}
			q := u.Query()
			q.Set("after_id", cursor)
			u.RawQuery = q.Encode()
			pageURL = u.String()
		}
		r, err := http.NewRequestWithContext(requestCtx, http.MethodGet, pageURL, nil)
		if err != nil {
			return nil, &Error{Code: "configuration", Message: "model request could not be created"}
		}
		if nativeAnthropic {
			r.Header.Set("x-api-key", token)
			r.Header.Set("anthropic-version", "2023-06-01")
		} else if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		r.Header.Set("Accept", "application/json")
		response, err := client.Do(r)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			code := "network_error"
			if errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
				code = "timeout"
			}
			return nil, &Error{Code: code, Message: "model request did not complete"}
		}
		if response.StatusCode < 200 || response.StatusCode >= 300 {
			_ = response.Body.Close()
			code := "request_rejected"
			switch {
			case response.StatusCode == 401 || response.StatusCode == 403:
				code = "authentication"
			case response.StatusCode == 404 || response.StatusCode == 405 || response.StatusCode == 501:
				code = "models_unavailable"
			case response.StatusCode == 429:
				code = "rate_limit"
			case response.StatusCode >= 500:
				code = "server_error"
			case response.StatusCode >= 300 && response.StatusCode < 400:
				code = "configuration"
			}
			return nil, &Error{Code: code, Message: "model list unavailable; enter a model ID manually", Status: response.StatusCode}
		}
		data, err := io.ReadAll(io.LimitReader(response.Body, (1<<20)+1))
		_ = response.Body.Close()
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if nativeAnthropic && errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
				return nil, &Error{Code: "timeout", Message: "model request did not complete"}
			}
			return nil, &Error{Code: "network_error", Message: "model response could not be read"}
		}
		type modelList struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		var result modelList
		page := struct {
			*modelList
			HasMore *bool  `json:"has_more"`
			LastID  string `json:"last_id"`
		}{modelList: &result}
		var payload any = &result
		if nativeAnthropic {
			payload = &page
		}
		if len(data) > 1<<20 || json.Unmarshal(data, payload) != nil ||
			(nativeAnthropic && (result.Data == nil || page.HasMore == nil)) {
			return nil, &Error{Code: "invalid_output", Message: "model list has an invalid format"}
		}
		for _, item := range result.Data {
			if item.ID != "" && len(item.ID) <= 256 && strings.IndexFunc(item.ID, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) == -1 {
				models = append(models, item.ID)
			}
		}
		if !nativeAnthropic || !*page.HasMore {
			break
		}
		cursor = page.LastID
		if len(result.Data) == 0 || cursor != result.Data[len(result.Data)-1].ID ||
			cursor == "" || len(cursor) > 256 || strings.IndexFunc(cursor, func(r rune) bool { return unicode.IsControl(r) || unicode.IsSpace(r) }) != -1 || cursors[cursor] {
			return nil, &Error{Code: "invalid_output", Message: "model list has an invalid pagination cursor"}
		}
		cursors[cursor] = true
	}
	slices.Sort(models)
	models = slices.Compact(models)
	if len(models) == 0 {
		return nil, &Error{Code: "models_unavailable", Message: "no models listed; enter a model ID manually"}
	}
	return models, nil
}
