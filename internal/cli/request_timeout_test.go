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

const (
	testMiMo        = "xiaomi-mimo"
	testOpenAI      = "openai"
	testCompatible  = "openai-compatible"
	testProviderURL = "https://example.invalid/v1"
	testModel       = "model"
)

func isolateProviderConfig(t *testing.T) {
	t.Helper()
	t.Setenv("MARINADOREVIEW_CONFIG", "")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

func TestRequestTimeoutFlagControlsNewRoute(t *testing.T) {
	isolateProviderConfig(t)
	a, err := parseArguments(testReviewCommand, []string{
		"--base-url", "https://provider.example/v1", "--model", "review-model",
		"--no-fallback", "--request-timeout-seconds", "2400",
	}, io.Discard)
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
	args := []string{"run", testInputFlag, "-", "--request-timeout-seconds", "3300"}
	code := Run(args, bytes.NewBufferString(`{}`), &out, &diagnostic)
	if code != 2 || out.Len() != 0 {
		t.Fatalf("saved plan accepted a changed timeout: exit %d, output %s, diagnostic %s",
			code, out.String(), diagnostic.String())
	}
}

func TestDirectMimoRouteUsesMarinaWireSettings(t *testing.T) {
	isolateProviderConfig(t)
	_, route, err := routing(arguments{providerArguments: providerArguments{
		provider: testMiMo, baseURL: "https://mimo.example/v1", model: "custom-model-id", noFallback: true,
	}})
	p := route.Primary.Profile
	if err != nil || p.ResponseFormat != "json_object" || p.TimeoutSeconds != 3300 || !hasMiMoSettings(p) {
		t.Fatalf("direct MiMo settings differ from Marina: %+v %v", route, err)
	}
	_, other, err := routing(arguments{providerArguments: providerArguments{
		provider: testOpenAI, baseURL: "https://other.example/v1", model: "mimo-v2.6-pro", noFallback: true,
	}})
	if err != nil || other.Primary.Profile.Provider != config.ProviderOpenAI ||
		other.Primary.Profile.Stream || other.Primary.Profile.ResponseFormat != "json_schema" {
		t.Fatalf("model name changed the explicit provider: %+v %v", other, err)
	}
}

func TestDirectXiaomiMiMoCanUseItsStandardURL(t *testing.T) {
	isolateProviderConfig(t)
	_, route, err := routing(arguments{providerArguments: providerArguments{
		provider: testMiMo, model: "chosen-model", noFallback: true,
	}})
	if err != nil || route.Primary.Profile.BaseURL != "https://token-plan-sgp.xiaomimimo.com/v1" ||
		route.Primary.Profile.Provider != config.ProviderXiaomiMiMo {
		t.Fatalf("direct MiMo default URL was not selected: %+v %v", route, err)
	}
}

func hasMiMoSettings(p config.Profile) bool {
	return p.Stream && p.OutputTokenParameter == "max_completion_tokens" &&
		string(p.ExtraParameters["thinking"]) == `{"type":"enabled"}`
}

func nativeProviderConfig(t *testing.T, url, model string, extra map[string]json.RawMessage) string {
	t.Helper()
	const name = "native-profile"
	cfg := config.Config{
		Version: 1, Routing: config.Routing{Primary: name},
		Profiles: map[string]config.Profile{
			name: {Backend: "anthropic", BaseURL: url, Model: model, APIKey: "saved-key", ExtraParameters: extra},
		},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNativeProviderSwitchUsesCompatibleDefaults(t *testing.T) {
	path := nativeProviderConfig(t, "https://api.anthropic.com/v1", "claude-old", map[string]json.RawMessage{
		"metadata": json.RawMessage(`{"user_id":"x"}`),
	})
	for _, tc := range []struct {
		provider, url, model, wantURL string
		wantError                     bool
	}{
		{testOpenAI, "", "gpt-test", "https://api.openai.com/v1", false},
		{testOpenAI, testProviderURL, "gpt-test", testProviderURL, false},
		{testCompatible, "", testModel, "", true},
		{testCompatible, testProviderURL, testModel, testProviderURL, false},
		{testOpenAI, "", "", "", true},
		{testMiMo, "", "mimo-test", config.XiaomiMiMoBaseURL, false},
	} {
		t.Run(tc.provider+tc.url+tc.model, func(t *testing.T) {
			c, route, err := routing(arguments{providerArguments: providerArguments{
				config: path, provider: tc.provider, baseURL: tc.url, model: tc.model,
			}})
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
			if p.Backend != testCompatible || p.BaseURL != tc.wantURL || p.Model != tc.model {
				t.Fatalf("wrong profile: %+v", p)
			}
			if tc.provider != testMiMo && len(p.ExtraParameters) != 0 {
				t.Fatal("native parameters crossed backend")
			}
			if tc.provider == testMiMo && !hasMiMoSettings(p) {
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
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer one-time" ||
			r.Header.Get("x-api-key") != "" {
			t.Error("wrong endpoint or authorization")
		}
		_, _ = fmt.Fprint(w, `{"choices":[{"message":{"content":"{\"ok\":true}"},"finish_reason":"stop"}]}`)
	}))
	defer server.Close()
	path := nativeProviderConfig(t, server.URL+"/v1", "old", nil)
	c, route, err := routing(arguments{providerArguments: providerArguments{
		config: path, provider: testOpenAI, baseURL: server.URL + "/v1", model: "new", apiKey: "one-time",
	}})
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
