package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

func staticBundleArguments(t *testing.T, cwd string) ([]string, string) {
	t.Helper()
	repo := staticTestRepositoryPair(t, map[string]string{"main.go": "package main\n"}, map[string]string{"main.go": "package main\n// This is a changed comment that exceeds the configured line length.\n"})
	revision := func(ref string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", "-C", repo, "rev-parse", ref)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	base, head := revision("HEAD^"), revision("HEAD")
	dir := filepath.Join(cwd, "artifacts")
	return []string{"review", "--repo", repo, "--base-sha", base, "--start-sha", base, "--head-sha", head, "--artifacts-dir", dir}, dir
}

func invokeStaticBundle(t *testing.T, cwd string, wantCode int, args ...string) engine.ArtifactBundle {
	t.Helper()
	code, output, diagnostic := runStaticTestCLI(t, cwd, args...)
	if code != wantCode {
		t.Fatalf("exit %d, want %d: %s", code, wantCode, diagnostic)
	}
	var manifest engine.ArtifactBundle
	if err := json.Unmarshal(output, &manifest); err != nil || manifest.Kind != "ReviewArtifactBundle" {
		t.Fatalf("invalid bundle output %s: %v", output, err)
	}
	return manifest
}

func TestBundleLocalAnalysisAndStoppedArchive(t *testing.T) {
	for _, tc := range []struct {
		mode string
		code int
	}{{"static", 0}, {"all", 10}} {
		t.Run(tc.mode, func(t *testing.T) {
			cwd := t.TempDir()
			policy := writeStaticTestConfig(t, cwd, "max_line_length = 30\nseverity.max_line_length = \"warning\"\n")
			args, dir := staticBundleArguments(t, cwd)
			args = append(args, "--mode", tc.mode, "--config", filepath.Join(cwd, "missing-provider.json"))
			if tc.mode == "all" {
				args = append(args, "--stop-before-ai-on", "warning")
			}
			first := invokeStaticBundle(t, cwd, tc.code, args...)
			ref := first.Entries["static"]
			if ref.Sha256 == "" || first.Entries["snapshot"].Sha256 == "" || first.Entries["plan"].Sha256 != "" || first.Entries["result"].Sha256 != "" || first.FinishedAt == nil {
				t.Fatalf("expected a finished local result without a plan or model result: %+v", first)
			}
			if _, err := os.Lstat(filepath.Join(dir, "execution")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("unexpected execution directory: %v", err)
			}
			if err := os.WriteFile(policy, []byte("invalid TOML = ["), 0600); err != nil {
				t.Fatal(err)
			}
			reopened := invokeStaticBundle(t, cwd, tc.code, args...)
			if reopened.InvocationSha256 != first.InvocationSha256 || reopened.Entries["static"].Sha256 != ref.Sha256 || !reopened.FinishedAt.Equal(*first.FinishedAt) {
				t.Fatal("resuming changed the saved local result")
			}
			archivePath := filepath.Join(cwd, "archive.json")
			exportDir := filepath.Join(cwd, "export")
			invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", dir, "--output", archivePath, "--export-dir", exportDir)
			data, err := os.ReadFile(archivePath)
			if err != nil {
				t.Fatal(err)
			}
			var archive struct {
				Kind      string              `json:"kind"`
				StaticRef runstore.ContentRef `json:"staticRef"`
			}
			if err = json.Unmarshal(data, &archive); err != nil || archive.Kind != "StaticReviewArchive" || archive.StaticRef.Sha256 != ref.Sha256 {
				t.Fatalf("invalid local archive %s: %v", data, err)
			}
			exported := invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", exportDir)
			if exported.Entries["static"].Sha256 != ref.Sha256 {
				t.Fatal("export dropped the static result reference")
			}
			bundle, err := engine.OpenBundle(dir, "")
			if err != nil {
				t.Fatal(err)
			}
			delete(bundle.Manifest.Entries, "archive")
			bundle.Manifest.FinishedAt, bundle.Manifest.Status = nil, "prepared"
			if err := bundle.SaveManifest(); err != nil {
				t.Fatal(err)
			}
			recovered := invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", dir)
			if recovered.Entries["static"].Sha256 != ref.Sha256 || recovered.Entries["archive"].Sha256 == "" || recovered.FinishedAt == nil {
				t.Fatal("offline recovery lost the committed decision")
			}
		})
	}
}

func TestBundleAllReusesStaticStageAfterRoutingFailureAndResume(t *testing.T) {
	cwd := t.TempDir()
	policy := writeStaticTestConfig(t, cwd, "max_line_length = 30\n")
	args, dir := staticBundleArguments(t, cwd)
	provider := filepath.Join(cwd, "provider.json")
	if err := os.WriteFile(provider, []byte("broken provider config"), 0600); err != nil {
		t.Fatal(err)
	}
	args = append(args, "--config", provider, "--no-fallback")
	code, _, diagnostic := runStaticTestCLI(t, cwd, args...)
	if code == 0 || !strings.Contains(diagnostic, "configuration") {
		t.Fatalf("expected a routing failure, got %d: %s", code, diagnostic)
	}
	saved, err := engine.OpenBundle(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	ref := saved.Manifest.Entries["static"]
	if ref.Sha256 == "" || saved.Manifest.Entries["plan"].Sha256 != "" {
		t.Fatal("routing failure lost the local result or wrote an executable plan")
	}
	if err = os.WriteFile(policy, []byte("invalid TOML = ["), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		bundle, err := engine.OpenBundle(dir, "")
		if err != nil || bundle.Manifest.Entries["static"].Sha256 != ref.Sha256 {
			t.Error("provider request started before static result was durable", err)
		}
		var request struct {
			Messages []struct{ Content string }
		}
		if err = json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) < 2 {
			t.Error("invalid request", err)
			return
		}
		var input struct {
			Batch struct{ Blocks []struct{ ID string } }
		}
		if err = json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil || strings.Contains(request.Messages[1].Content, "MAX_LINE_LENGTH") {
			t.Error("invalid batch or local findings in provider input", err)
			return
		}
		ids := []string{}
		for _, block := range input.Batch.Blocks {
			ids = append(ids, block.ID)
		}
		model, _ := json.Marshal(map[string]any{"checkedBlockIds": ids, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": []any{}})
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(model)}, "finish_reason": "stop"}}})
	}))
	defer server.Close()
	t.Setenv("MTR_STATIC_BUNDLE_TOKEN", "test-token")
	config := `{"version":1,"routing":{"primary":"local"},"profiles":{"local":{"baseUrl":"` + server.URL + `","model":"fake","apiKeyEnv":"MTR_STATIC_BUNDLE_TOKEN","contextLength":65536}}}`
	if err = os.WriteFile(provider, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	first := invokeStaticBundle(t, cwd, 0, args...)
	second := invokeStaticBundle(t, cwd, 0, args...)
	if calls.Load() != 1 || first.Entries["static"].Sha256 != ref.Sha256 || second.Entries["static"].Sha256 != ref.Sha256 || second.PlanHash != first.PlanHash {
		t.Fatal("resume changed local/AI identity or repeated a paid request")
	}
	bundle, err := engine.OpenBundle(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	planRef := bundle.Manifest.Entries["plan"]
	identity := bundle.Manifest.AIInvocationSHA256
	delete(bundle.Manifest.Entries, "plan")
	bundle.Manifest.AIInvocationSHA256 = ""
	if err := bundle.SaveManifest(); err != nil {
		t.Fatal(err)
	}
	code, _, diagnostic = runStaticTestCLI(t, cwd, args...)
	if code == 0 || !strings.Contains(diagnostic, "no committed AI invocation") || calls.Load() != 1 {
		t.Fatal("provider artifacts with no saved AI invocation were accepted", diagnostic)
	}
	bundle.Manifest.Entries["plan"], bundle.Manifest.AIInvocationSHA256 = planRef, identity
	if err := bundle.SaveManifest(); err != nil {
		t.Fatal(err)
	}
	ref = bundle.Manifest.Entries["static"]
	if err := os.WriteFile(filepath.Join(dir, ref.Parts[0].File), []byte("corrupt result"), 0600); err != nil {
		t.Fatal(err)
	}
	code, _, _ = runStaticTestCLI(t, cwd, args...)
	if code == 0 || calls.Load() != 1 {
		t.Fatal("corrupt local result was accepted or repeated paid inference")
	}
}

func TestBundleOutputProtectsCanonicalArtifactPaths(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(t.TempDir(), alias); err != nil {
		t.Fatal(err)
	}
	canonical := filepath.Join(root, "bundle")
	directory := alias + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "bundle"
	if err := os.Mkdir(canonical, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bundle.json", "BUNDLE.JSON", "state.json", "ai-invocation.json", "execution/result.json", "content/part.bin"} {
		if err := validateBundleOutput(directory, filepath.Join(canonical, name)); err == nil {
			t.Errorf("accepted protected destination %s", name)
		}
	}
	if err := validateBundleOutput(directory, filepath.Join(canonical, "local-reference.json")); err != nil {
		t.Fatal(err)
	}
}

type cancelAfterBundleStatic struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *cancelAfterBundleStatic) Write(data []byte) (int, error) {
	var progress struct{ Phase, Status string }
	if err := json.Unmarshal(data, &progress); err == nil && progress.Phase == "static" && progress.Status == "completed" {
		w.cancel()
	}
	return w.Buffer.Write(data)
}

func TestBundleCancellationAfterStaticKeepsSavedStage(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	writeStaticTestConfig(t, cwd, "max_line_length = 30\n")
	args, dir := staticBundleArguments(t, cwd)
	args = append(args, "--config", filepath.Join(cwd, "missing-provider.json"))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var output bytes.Buffer
	diagnostic := &cancelAfterBundleStatic{cancel: cancel}
	if code := RunContext(ctx, args, bytes.NewReader(nil), &output, diagnostic); code != 130 {
		t.Fatalf("exit %d: %s", code, diagnostic.String())
	}
	var manifest engine.ArtifactBundle
	if err := json.Unmarshal(output.Bytes(), &manifest); err != nil || manifest.Entries["static"].Sha256 == "" {
		t.Fatal("cancellation lost the published local reference", err)
	}
	bundle, err := engine.OpenBundle(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	stage, err := bundle.StaticStageContext(t.Context())
	if err != nil || stage == nil || bundle.Manifest.Entries["static"].Sha256 != manifest.Entries["static"].Sha256 || bundle.Manifest.AIInvocationSHA256 != "" {
		t.Fatal("canceled invocation left inconsistent static or AI artifacts", err)
	}
}
