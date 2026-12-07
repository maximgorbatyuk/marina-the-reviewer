package config

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestAnthropicBackendInference(t *testing.T) {
	for _, tc := range []struct{ url, backend, want string }{
		{"https://api.anthropic.com", "", "anthropic"}, {"https://api.anthropic.com/v1/messages", "", "anthropic"},
		{"https://api.anthropic.com/v1", "openai-compatible", "openai-compatible"}, {"https://api.anthropic.com.evil/v1", "", "openai-compatible"},
	} {
		p := Profile{BaseURL: tc.url, Model: "test", Backend: tc.backend}
		if err := normalize(&p); err != nil || p.Backend != tc.want {
			t.Errorf("%s: backend %s, error %v", tc.url, p.Backend, err)
		}
	}
}

func TestAnthropicOverrideKeepsNativeEndpointAndGuardsCredential(t *testing.T) {
	cfg := Config{Version: 1, Routing: Routing{Primary: "saved"}, Profiles: map[string]Profile{"saved": {Backend: "anthropic", BaseURL: "https://example.invalid/v1", Model: "model", APIKey: "secret", ContextLength: 4096}}}
	route, err := ResolveRouting(cfg, Overrides{Provider: ProviderAnthropic})
	if err != nil {
		t.Fatal(err)
	}
	if route.Primary.Profile.BaseURL != "https://example.invalid/v1" || route.Primary.Profile.MaximumOutputTokens != 820 {
		t.Fatalf("unexpected profile: %+v", route.Primary.Profile)
	}
	if _, err = ResolveToken(route.Primary, cfg, nil); err != nil {
		t.Fatal(err)
	}
	route.Primary.Profile.Backend = "openai-compatible"
	if _, err = ResolveToken(route.Primary, cfg, nil); err == nil {
		t.Fatal("credential crossed backend")
	}
}

func TestAnthropicURLOverridePreservesExtrasOnlyOnCompatibleTransport(t *testing.T) {
	for _, tc := range []struct {
		baseURL   string
		wantExtra bool
	}{
		{"https://api.anthropic.com/v1", true},
		{"https://api.openai.com/v1", false},
	} {
		t.Run(tc.baseURL, func(t *testing.T) {
			cfg := Config{Version: 1, Routing: Routing{Primary: "saved"}, Profiles: map[string]Profile{"saved": {
				BaseURL: tc.baseURL, Model: "model", ExtraParameters: map[string]json.RawMessage{"metadata": json.RawMessage(`{"user_id":"test"}`)},
			}}}
			route, err := ResolveRouting(cfg, Overrides{BaseURL: "https://api.anthropic.com/v1"})
			if err != nil {
				t.Fatal(err)
			}
			p := route.Primary.Profile
			if p.Backend != "anthropic" || (len(p.ExtraParameters) != 0) != tc.wantExtra {
				t.Fatalf("unexpected backend %q or extras %s", p.Backend, p.ExtraParameters)
			}
		})
	}
}

func TestAnthropicConfigSchemaAllowsBackendInference(t *testing.T) {
	schema, err := os.ReadFile("../../schemas/config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	const uri = "https://schema.example.invalid/config"
	if err := compiler.AddResource(uri, document); err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile(uri)
	if err != nil {
		t.Fatal(err)
	}
	const data = `{"version":1,"routing":{"primary":"native"},"profiles":{"native":{"baseUrl":"https://api.anthropic.com","model":"fake"}}}`
	instance, err := jsonschema.UnmarshalJSON(strings.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var cfg Config
	if err := json.Unmarshal([]byte(data), &cfg); err != nil {
		t.Fatal(err)
	}
	resolved, err := ResolveProfile(cfg, "native")
	if err != nil || resolved.Profile.Backend != "anthropic" {
		t.Fatalf("config did not infer Anthropic: %+v, %v", resolved, err)
	}
	if err := compiled.Validate(instance); err != nil {
		t.Fatal(err)
	}
}
