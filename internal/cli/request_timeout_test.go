package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/ai"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
)

func TestRequestTimeoutFlagControlsNewRoute(t *testing.T) {
	t.Setenv("MARINADOREVIEW_CONFIG", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a, err := parseArguments("review", []string{"--base-url", "https://provider.example/v1", "--model", "review-model", "--no-fallback", "--request-timeout-seconds", "2400"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	_, route, err := routing(a)
	if err != nil || route.Primary.Profile.TimeoutSeconds != 2400 {
		t.Fatalf("client timeout was not frozen: %+v %v", route, err)
	}
}

func TestSavedPlanRejectsRequestTimeoutOverride(t *testing.T) {
	var out, diagnostic bytes.Buffer
	code := Run([]string{"run", "--input", "-", "--request-timeout-seconds", "3300"}, bytes.NewBufferString(`{}`), &out, &diagnostic)
	if code != 2 || out.Len() != 0 {
		t.Fatalf("saved plan accepted a changed timeout: exit %d, output %s, diagnostic %s", code, out.String(), diagnostic.String())
	}
}

func TestDirectMimoRouteUsesMarinaWireSettings(t *testing.T) {
	t.Setenv("MARINADOREVIEW_CONFIG", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	_, route, err := routing(arguments{provider: "xiaomi-mimo", baseURL: "https://mimo.example/v1", model: "custom-model-id", noFallback: true})
	p := route.Primary.Profile
	if err != nil || !p.Stream || p.ResponseFormat != "json_object" || p.OutputTokenParameter != "max_completion_tokens" || p.TimeoutSeconds != 3300 || string(p.ExtraParameters["thinking"]) != `{"type":"enabled"}` {
		t.Fatalf("direct MiMo settings differ from Marina: %+v %v", route, err)
	}
	_, other, err := routing(arguments{provider: "openai", baseURL: "https://other.example/v1", model: "mimo-v2.6-pro", noFallback: true})
	if err != nil || other.Primary.Profile.Provider != config.ProviderOpenAI || other.Primary.Profile.Stream || other.Primary.Profile.ResponseFormat != "json_schema" {
		t.Fatalf("model name changed the explicit provider: %+v %v", other, err)
	}
}

func TestDirectXiaomiMiMoCanUseItsStandardURL(t *testing.T) {
	t.Setenv("MARINADOREVIEW_CONFIG", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	_, route, err := routing(arguments{provider: "xiaomi-mimo", model: "chosen-model", noFallback: true})
	if err != nil || route.Primary.Profile.BaseURL != "https://token-plan-sgp.xiaomimimo.com/v1" || route.Primary.Profile.Provider != config.ProviderXiaomiMiMo {
		t.Fatalf("direct MiMo default URL was not selected: %+v %v", route, err)
	}
}

func TestNativeProviderSwitchUsesCompatibleDefaults(t *testing.T) {
	cfg := config.Config{Version: 1, Routing: config.Routing{Primary: "native"}, Profiles: map[string]config.Profile{"native": {Backend: "anthropic", BaseURL: "https://api.anthropic.com/v1", Model: "claude-old", APIKey: "saved-key", ExtraParameters: map[string]json.RawMessage{"metadata": json.RawMessage(`{"user_id":"x"}`)}}}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		provider, url, model, wantURL string
		wantError                     bool
	}{
		{"openai", "", "gpt-test", "https://api.openai.com/v1", false},
		{"openai", "https://example.invalid/v1", "gpt-test", "https://example.invalid/v1", false},
		{"openai-compatible", "", "model", "", true},
		{"openai-compatible", "https://example.invalid/v1", "model", "https://example.invalid/v1", false},
		{"openai", "", "", "", true},
		{"xiaomi-mimo", "", "mimo-test", config.XiaomiMiMoBaseURL, false},
	} {
		t.Run(tc.provider+tc.url+tc.model, func(t *testing.T) {
			c, route, err := routing(arguments{config: path, provider: tc.provider, baseURL: tc.url, model: tc.model})
			if tc.wantError {
				if err == nil {
					t.Fatal("missing required override accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			p := route.Primary.Profile
			if p.Backend != "openai-compatible" || p.BaseURL != tc.wantURL || p.Model != tc.model || len(p.ExtraParameters) > 0 && tc.provider != "xiaomi-mimo" {
				t.Fatalf("wrong profile: %+v", p)
			}
			if tc.provider == "xiaomi-mimo" && (!p.Stream || p.OutputTokenParameter != "max_completion_tokens" || string(p.ExtraParameters["thinking"]) != `{"type":"enabled"}`) {
				t.Fatalf("wrong MiMo defaults: %+v", p)
			}
			if _, err := config.ResolveToken(route.Primary, c, route.RuntimeSecrets); err == nil {
				t.Fatal("saved key crossed backend")
			}
		})
	}
}

func TestNativeProviderSwitchUsesCompatibleWireAndCredentialOverride(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer one-time" || r.Header.Get("x-api-key") != "" {
			t.Error("wrong endpoint or authorization")
		}
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	cfg := config.Config{Version: 1, Routing: config.Routing{Primary: "native"}, Profiles: map[string]config.Profile{"native": {Backend: "anthropic", BaseURL: server.URL + "/v1", Model: "old", APIKey: "saved-key"}}}
	data, _ := json.Marshal(cfg)
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	c, route, err := routing(arguments{config: path, provider: "openai", baseURL: server.URL + "/v1", model: "new", apiKey: "one-time"})
	if err != nil {
		t.Fatal(err)
	}
	token, err := config.ResolveToken(route.Primary, c, route.RuntimeSecrets)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ai.Probe(context.Background(), route.Primary, token); err != nil || calls != 1 {
		t.Fatalf("probe: %v, calls %d", err, calls)
	}
}
