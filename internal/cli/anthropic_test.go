package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestAnthropicReviewWorkflow(t *testing.T) {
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
		output, err := json.Marshal(map[string]any{"checkedBlockIds": ids, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": []string{`\u0077orkflow-fake-secret`}})
		if err != nil {
			t.Error(err)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "thinking", "thinking": secret}, map[string]any{"type": "text", "text": string(output)}}, "stop_reason": "end_turn", "usage": map[string]int{"input_tokens": 5, "output_tokens": 2}}); err != nil {
			t.Error(err)
		}
	}))
	defer upstream.Close()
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
	data := `{"version":1,"routing":{"primary":"anthropic"},"profiles":{"anthropic":{"backend":"anthropic","baseUrl":"` + upstream.URL + `","model":"fake","apiKeyEnv":"ANTHROPIC_TEST_KEY","contextLength":65536,"responseFormat":"json_schema"}}}`
	if err := os.WriteFile(conf, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errs bytes.Buffer
	result := filepath.Join(dir, "result.json")
	archive := filepath.Join(dir, "archive.json")
	runDir := filepath.Join(dir, "run")
	code := RunContext(t.Context(), []string{"review", "--repo", repo, "--base", "HEAD~1", "--head", "HEAD", "--config", conf, "--run-dir", runDir, "--output", result, "--archive-output", archive}, strings.NewReader(""), &out, &errs)
	if code != 0 {
		t.Fatalf("exit %d: %s %s", code, out.String(), errs.String())
	}
	resultData, err := os.ReadFile(result)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resultData), `"complete"`) || strings.Contains(string(resultData), "orkflow-fake-secret") || !strings.Contains(string(resultData), "[REDACTED]") || strings.Contains(errs.String(), secret) {
		t.Fatal("expected a complete review with a redacted dependency")
	}
	archiveData, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(archiveData, []byte("orkflow-fake-secret")) || !bytes.Contains(archiveData, []byte("[REDACTED]")) {
		t.Fatal("archive did not mask the provider token")
	}
	if err := filepath.WalkDir(runDir, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(data, []byte("orkflow-fake-secret")) {
			t.Errorf("credential in %s", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
