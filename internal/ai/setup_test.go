package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPresetsUseExistingBackend(t *testing.T) {
	seen := map[string]bool{}
	for _, p := range Presets() {
		if p.Name == "" || seen[p.Name] {
			t.Fatal("duplicate or empty preset")
		}
		seen[p.Name] = true
		if (p.Profile.Backend != "openai-compatible" && p.Profile.Backend != "anthropic") || p.Profile.Model != "" {
			t.Fatal("preset changed backend or selected a model")
		}
	}
	if len(seen) < 6 {
		t.Fatal("provider list incomplete")
	}
}

func TestListModelsPathsAndAuthentication(t *testing.T) {
	for _, path := range []string{"/v1", "/api/v1", "/openai/v1", "/api/v1/chat/completions"} {
		t.Run(path, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				want := strings.TrimSuffix(path, "/chat/completions") + "/models"
				if r.URL.Path != want || r.Method != "GET" || r.Header.Get("Authorization") != "Bearer test-value" {
					t.Error("wrong model discovery request")
				}
				_, _ = fmt.Fprint(w, `{"data":[{"id":"z"},{"id":"a"},{"id":"a"},{"id":"bad\u001b[2J"}]}`)
			}))
			defer s.Close()
			p := provider(s.URL, false)
			p.Profile.BaseURL = s.URL + path
			models, err := ListModels(context.Background(), p, "test-value")
			if err != nil || !reflect.DeepEqual(models, []string{"a", "z"}) {
				t.Fatalf("models %v: %v", models, err)
			}
		})
	}
}

func TestListModelsErrorsAndCancellation(t *testing.T) {
	for status, code := range map[int]string{401: "authentication", 403: "authentication", 404: "models_unavailable", 405: "models_unavailable", 429: "rate_limit", 500: "server_error", 501: "models_unavailable", 302: "configuration"} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, "reflected-test-value")
			}))
			defer s.Close()
			_, err := ListModels(context.Background(), provider(s.URL, false), "reflected-test-value")
			var e *Error
			if !errors.As(err, &e) || e.Code != code || strings.Contains(err.Error(), "reflected-test-value") {
				t.Fatalf("wrong safe error: %v", err)
			}
		})
	}
	for _, body := range []string{`broken`, `{"data":null}`, `{"data":[]}`, `{"data":[{"id":"a"}]} trailing`, strings.Repeat("x", (1<<20)+1)} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) }))
		_, err := ListModels(context.Background(), provider(s.URL, false), "")
		s.Close()
		if err == nil {
			t.Fatal("unavailable or malformed models accepted")
		}
	}
	s := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer s.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := ListModels(ctx, provider(s.URL, false), ""); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestProbeUsesSelectedProfileOnce(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer test-value" || string(body["model"]) != `"model"` || string(body["max_completion_tokens"]) != "128" || string(body["reasoning_effort"]) != `"low"` {
			t.Error("profile settings ignored")
		}
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}]}`)
	}))
	defer s.Close()
	p := provider(s.URL, false)
	p.Profile.MaximumOutputTokens = 128
	p.Profile.ExtraParameters = map[string]json.RawMessage{"reasoning_effort": json.RawMessage(`"low"`)}
	result, err := Probe(context.Background(), p, "test-value")
	if err != nil || result.Elapsed <= 0 || calls.Load() != 1 {
		t.Fatalf("probe: %v, calls %d", err, calls.Load())
	}
}

func TestProbeFailureHasNoRetryOrSensitiveOutput(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(503)
		_, _ = fmt.Fprint(w, "test-value")
	}))
	defer s.Close()
	p := provider(s.URL, false)
	p.Profile.MaximumAttempts = 5
	_, err := Probe(context.Background(), p, "test-value")
	if err == nil || strings.Contains(err.Error(), "test-value") || calls.Load() != 1 {
		t.Fatal("probe retried or exposed server content")
	}
}

func TestListModelsDoesNotFollowRedirect(t *testing.T) {
	var leaked atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) { leaked.Add(1) }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, http.StatusFound) }))
	defer source.Close()
	if _, err := ListModels(context.Background(), provider(source.URL, false), "synthetic-private-value"); err == nil || leaked.Load() != 0 {
		t.Fatal("redirect forwarded request")
	}
}

func TestListModelsAnthropicPagination(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/models" || r.Header.Get("x-api-key") != "test-value" || r.Header.Get("anthropic-version") != "2023-06-01" || r.Header.Get("Accept") != "application/json" {
			t.Error("invalid native request")
		}
		switch calls.Add(1) {
		case 1:
			if r.URL.Query().Get("after_id") != "" {
				t.Error("unexpected cursor")
			}
			_, _ = fmt.Fprint(w, `{"data":[{"id":"z"},{"id":"id/+?="}],"has_more":true,"last_id":"id/+?="}`)
		case 2:
			if r.URL.Query().Get("after_id") != "id/+?=" {
				t.Error("cursor lost")
			}
			_, _ = fmt.Fprint(w, `{"data":[{"id":"id/+?="},{"id":"b"}],"has_more":false}`)
		default:
			t.Error("unexpected page")
		}
	}))
	defer s.Close()
	p := provider(s.URL, false)
	p.Profile.Backend = "anthropic"
	models, err := ListModels(context.Background(), p, "test-value")
	if err != nil || calls.Load() != 2 || !reflect.DeepEqual(models, []string{"b", "id/+?=", "z"}) {
		t.Fatalf("models %v, calls %d, error %v", models, calls.Load(), err)
	}
}

func TestListModelsAnthropicRejectsBadPagination(t *testing.T) {
	for _, body := range []string{`{"data":[{"id":"a"}],"has_more":true}`, `{"data":[{"id":"a"}],"has_more":true,"last_id":"a"}`} {
		t.Run(body, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) > 3 {
					t.Error("pagination did not stop")
					w.WriteHeader(500)
					return
				}
				_, _ = fmt.Fprint(w, body)
			}))
			defer s.Close()
			p := provider(s.URL, false)
			p.Profile.Backend = "anthropic"
			models, err := ListModels(context.Background(), p, "")
			if err == nil || len(models) != 0 {
				t.Fatalf("incomplete models accepted: %v %v", models, err)
			}
		})
	}
}

func TestListModelsCompatibleIgnoresPagination(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		_, _ = fmt.Fprint(w, `{"data":[{"id":"a"}],"has_more":"yes","last_id":17}`)
	}))
	defer s.Close()
	models, err := ListModels(context.Background(), provider(s.URL, false), "")
	if err != nil || calls.Load() != 1 || !reflect.DeepEqual(models, []string{"a"}) {
		t.Fatalf("models %v calls %d error %v", models, calls.Load(), err)
	}
}

func TestListModelsAnthropicValidatesLaterPage(t *testing.T) {
	for _, tc := range []struct {
		body  string
		valid bool
	}{
		{body: `{}`},
		{body: `null`},
		{body: `{"has_more":false}`},
		{body: `{"data":null,"has_more":false}`},
		{body: `{"data":[{"id":"a"}]}`},
		{body: `{"data":[{"id":"a"}],"has_more":null}`},
		{body: `{"data":[{"id":"a"}],"has_more":true,"last_id":"other"}`},
		{body: `{"data":[],"has_more":true,"last_id":"other"}`},
		{body: `{"data":[],"has_more":false,"last_id":null}`, valid: true},
	} {
		t.Run(tc.body, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				switch calls.Add(1) {
				case 1:
					_, _ = fmt.Fprint(w, `{"data":[{"id":"first"}],"has_more":true,"last_id":"first"}`)
				case 2:
					_, _ = fmt.Fprint(w, tc.body)
				default:
					_, _ = fmt.Fprint(w, `{"data":[{"id":"a"}],"has_more":false}`)
				}
			}))
			defer s.Close()
			p := provider(s.URL, false)
			p.Profile.Backend = "anthropic"
			models, err := ListModels(context.Background(), p, "")
			if calls.Load() != 2 {
				t.Fatalf("unexpected request count %d", calls.Load())
			}
			if tc.valid {
				if err != nil || !reflect.DeepEqual(models, []string{"first"}) {
					t.Fatalf("empty terminal page should preserve models: %v %v", models, err)
				}
				return
			}
			var e *Error
			if models != nil || !errors.As(err, &e) || e.Code != "invalid_output" {
				t.Fatalf("malformed native page: got %v %v", models, err)
			}
		})
	}
}

func TestListModelsBodyDeadline(t *testing.T) {
	for backend, code := range map[string]string{"openai-compatible": "network_error", "anthropic": "timeout"} {
		t.Run(backend, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if backend == "anthropic" && r.URL.Query().Get("after_id") == "" {
					_, _ = fmt.Fprint(w, `{"data":[{"id":"first"}],"has_more":true,"last_id":"first"}`)
					return
				}
				w.WriteHeader(http.StatusOK)
				if err := http.NewResponseController(w).Flush(); err != nil {
					t.Error(err)
					return
				}
				<-r.Context().Done()
			}))
			defer s.Close()
			p := provider(s.URL, false)
			p.Profile.Backend = backend
			p.Profile.TimeoutSeconds = 1
			models, err := ListModels(context.Background(), p, "")
			var e *Error
			if models != nil || !errors.As(err, &e) || e.Code != code {
				t.Fatalf("expected %s, got %v %v", code, models, err)
			}
		})
	}
}

func TestListModelsAnthropicLaterPageFails(t *testing.T) {
	for _, cancelPage := range []bool{false, true} {
		t.Run(fmt.Sprint(cancelPage), func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 {
					_, _ = fmt.Fprint(w, `{"data":[{"id":"first"}],"has_more":true,"last_id":"first"}`)
					return
				}
				if cancelPage {
					<-r.Context().Done()
					return
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			defer s.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			p := provider(s.URL, false)
			p.Profile.Backend = "anthropic"
			models, err := ListModels(ctx, p, "")
			if err == nil || len(models) != 0 || calls.Load() != 2 {
				t.Fatalf("partial result: %v calls %d error %v", models, calls.Load(), err)
			}
			if cancelPage && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("wrong cancellation: %v", err)
			}
		})
	}
}
