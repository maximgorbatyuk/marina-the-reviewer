package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"
)

func TestDirectProviderRouteUsesOneMillionTokenContext(t *testing.T) {
	isolateProviderConfig(t)
	_, route, err := routing(arguments{providerArguments: providerArguments{
		baseURL: "https://provider.example/v1", model: "direct-model", noFallback: true,
	}})
	if err != nil || route.Primary.Profile.ContextLength != 1048576 {
		t.Fatalf("direct provider has the wrong default context: %v %+v", err, route)
	}
}

func TestConfigInitPublishesConfigPath(t *testing.T) {
	t.Chdir(t.TempDir())
	const path = "providers.json"
	var output, diagnostic bytes.Buffer
	args := []string{commandConfig, configInitAction, testConfigFlag, path}
	code := Run(args, bytes.NewReader(nil), &output, &diagnostic)
	if code != 0 {
		t.Fatalf("config init exited with %d: %s", code, diagnostic.String())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, output.Bytes()); err != nil {
		t.Fatal(err)
	}
	if want := `{"config":"providers.json"}`; compact.String() != want {
		t.Fatalf("config init output %s, want %s", compact.String(), want)
	}
}
