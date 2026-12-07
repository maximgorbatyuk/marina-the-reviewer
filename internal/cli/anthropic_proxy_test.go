package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"

	"strings"
	"testing"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/anthropicproxy"
)

func TestAnthropicProxyCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, errOut bytes.Buffer
	if code := RunContext(ctx, []string{"anthropic-proxy", "--port", "0"}, strings.NewReader(""), &out, &errOut); code != 0 {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "http://127.0.0.1:") {
		t.Fatalf("missing address: %s", out.String())
	}
}
func TestAnthropicProxyPortValidation(t *testing.T) {
	var out, errOut bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if code := RunContext(ctx, []string{"anthropic-proxy", "--port", "-1"}, strings.NewReader(""), &out, &errOut); code != 2 {
		t.Fatalf("exit %d", code)
	}
}

type anthropicTestTransport struct {
	endpoint string
	base     http.RoundTripper
}

func (tr anthropicTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Hostname() != "api.anthropic.com" {
		return tr.base.RoundTrip(r)
	}
	target, err := url.Parse(tr.endpoint)
	if err != nil {
		return nil, err
	}
	clone := r.Clone(r.Context())
	clone.URL = target
	clone.Host = target.Host
	return tr.base.RoundTrip(clone)
}
func TestAnthropicProxyReviewWorkflow(t *testing.T) {
	const secret = "workflow-fake-secret"
	t.Setenv("ANTHROPIC_TEST_KEY", secret)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-api-key") != secret {
			t.Error("missing upstream key")
		}
		var req struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
			OutputConfig json.RawMessage `json:"output_config"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if len(req.OutputConfig) == 0 || len(req.Messages) != 1 {
			t.Error("invalid native request")
			return
		}
		var input struct {
			Batch struct {
				Blocks []struct {
					ID string `json:"id"`
				} `json:"blocks"`
			} `json:"batch"`
		}
		if err := json.Unmarshal([]byte(req.Messages[0].Content), &input); err != nil {
			t.Error(err)
			return
		}
		ids := []string{}
		for _, block := range input.Batch.Blocks {
			ids = append(ids, block.ID)
		}
		output, err := json.Marshal(map[string]any{"checkedBlockIds": ids, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": []any{}})
		if err != nil {
			t.Error(err)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": string(output)}}, "stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 5, "output_tokens": 2}}); err != nil {
			t.Error(err)
		}
	}))
	defer upstream.Close()
	previous := http.DefaultTransport
	http.DefaultTransport = anthropicTestTransport{upstream.URL, previous}
	defer func() { http.DefaultTransport = previous }()
	proxy := httptest.NewServer(anthropicproxy.Handler())
	defer proxy.Close()
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git: %s: %v", out, err)
		}
	}
	git("init", "--initial-branch=dev")
	path := filepath.Join(repo, "main.go")
	if err := os.WriteFile(path, []byte("package main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "base")
	if err := os.WriteFile(path, []byte("package main\nfunc main() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", "head")
	conf := filepath.Join(dir, "config.json")
	data := `{"version":1,"routing":{"primary":"anthropic"},"profiles":{"anthropic":{"baseUrl":"` + proxy.URL + `","model":"fake","apiKeyEnv":"ANTHROPIC_TEST_KEY","contextLength":65536,"responseFormat":"json_schema"}}}`
	if err := os.WriteFile(conf, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	result := filepath.Join(dir, "result.json")
	code := RunContext(t.Context(), []string{"review", "--repo", repo, "--base", "HEAD~1", "--head", "HEAD", "--config", conf, "--run-dir", filepath.Join(dir, "run"), "--output", result}, strings.NewReader(""), &out, &errs)
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errs.String())
	}
	resultData, err := os.ReadFile(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resultData), `"complete"`) || strings.Contains(string(resultData), secret) || strings.Contains(errs.String(), secret) {
		t.Fatalf("invalid result: %s %s", resultData, errs.String())
	}
}
