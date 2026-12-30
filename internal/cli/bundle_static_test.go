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
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

func assertBundleInvocation(t *testing.T, dir string, manifest engine.ArtifactBundle, version int) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "invocation.json"))
	if err != nil {
		t.Fatal(err)
	}
	if digest := review.Hash(string(raw)); digest != manifest.InvocationSha256 ||
		manifest.AIInvocationSHA256 != "" && digest != manifest.AIInvocationSHA256 {
		t.Fatalf("invocation digest %s does not match the manifest", digest)
	}
	var invocation struct {
		Version          int
		BaseSha          string
		StartSha         string
		HeadSha          string
		ResourcePolicy   engine.BundleResourcePolicy
		Repository       string
		RepositorySha256 string
		Mode             engine.ReviewMode
		StaticDigest     string
		PolicySha256     string
		TaskSha256       string
		Route            json.RawMessage
	}
	if err = json.Unmarshal(raw, &invocation); err != nil || invocation.Version != version ||
		invocation.BaseSha != manifest.BaseSha || invocation.StartSha != manifest.StartSha ||
		invocation.HeadSha != manifest.HeadSha || invocation.ResourcePolicy != manifest.ResourcePolicy {
		t.Fatalf("incorrect invocation metadata: %s: %v", raw, err)
	}
	if version == 1 && (invocation.Mode != manifest.Mode || invocation.StaticDigest != manifest.StaticDigest ||
		invocation.RepositorySha256 != manifest.RepositorySHA256) {
		t.Fatal("invocation does not describe the committed static stage")
	}
	if version == 2 && (invocation.Repository == "" || invocation.PolicySha256 == "" ||
		invocation.TaskSha256 == "" || len(invocation.Route) == 0) {
		t.Fatal("AI invocation is missing frozen provider inputs")
	}
	if _, err = os.Lstat(filepath.Join(dir, "ai-invocation.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected alternate invocation metadata file: %v", err)
	}
	return raw
}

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
	if args[0] == "review" {
		if i := slices.Index(args, "--output"); i >= 0 && args[i+1] != "-" {
			path := args[i+1]
			if !filepath.IsAbs(path) {
				path = filepath.Join(cwd, path)
			}
			if len(output) != 0 {
				t.Fatal("review published to stdout as well as --output")
			}
			output = readPublicationFile(t, path)
		}
		decodeNativeTest(t, output)
		dir := args[slices.Index(args, "--artifacts-dir")+1]
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(cwd, dir)
		}
		return readBundleManifestTest(t, dir)
	}
	var manifest engine.ArtifactBundle
	if err := json.Unmarshal(output, &manifest); err != nil || manifest.Kind != "ReviewArtifactBundle" {
		t.Fatalf("invalid bundle output %s: %v", output, err)
	}
	return manifest
}

func readBundleManifestTest(t *testing.T, dir string) engine.ArtifactBundle {
	t.Helper()
	bundle, err := engine.OpenBundle(dir, "")
	if err != nil || bundle.Manifest.InvocationSha256 == "" {
		t.Fatalf("missing committed bundle: %v", err)
	}
	return bundle.Manifest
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
			invocation := assertBundleInvocation(t, dir, first, 1)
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
			if !bytes.Equal(invocation, assertBundleInvocation(t, dir, reopened, 1)) {
				t.Fatal("static resume changed invocation metadata")
			}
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
			if !bytes.Equal(invocation, assertBundleInvocation(t, exportDir, exported, 1)) {
				t.Fatal("static export changed invocation metadata")
			}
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
	staticInvocation := assertBundleInvocation(t, dir, saved.Manifest, 1)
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
	aiInvocation := assertBundleInvocation(t, dir, second, 2)
	if second.AIInvocationSHA256 == "" || second.Entries["result"].Sha256 == "" {
		t.Fatal("combined review is missing AI metadata or result")
	}
	if calls.Load() != 1 || first.Entries["static"].Sha256 != ref.Sha256 || second.Entries["static"].Sha256 != ref.Sha256 || second.PlanHash != first.PlanHash {
		t.Fatal("resume changed local/AI identity or repeated a paid request")
	}
	bundle, err := engine.OpenBundle(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	stage, err := bundle.StaticStageContext(t.Context())
	if err != nil || stage == nil || len(stage.Report.Findings) == 0 {
		t.Fatalf("entries.static did not retain the expected findings: %v", err)
	}
	planRef := bundle.Manifest.Entries["plan"]
	invocationPath := filepath.Join(dir, "invocation.json")
	bundle.Manifest.InvocationSha256 = saved.Manifest.InvocationSha256
	delete(bundle.Manifest.Entries, "plan")
	bundle.Manifest.AIInvocationSHA256 = ""
	if err := bundle.SaveManifest(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(invocationPath, staticInvocation, 0600); err != nil {
		t.Fatal(err)
	}
	code, _, diagnostic = runStaticTestCLI(t, cwd, args...)
	if code == 0 || !strings.Contains(diagnostic, "no committed AI invocation") || calls.Load() != 1 {
		t.Fatal("provider artifacts with no saved AI invocation were accepted", diagnostic)
	}
	bundle.Manifest = second
	bundle.Manifest.Entries["plan"] = planRef
	if err := bundle.SaveManifest(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(invocationPath, aiInvocation, 0600); err != nil {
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
	for _, name := range []string{"bundle.json", "BUNDLE.JSON", "state.json", "invocation.json", "ai-invocation.json", "execution/result.json", "content/part.bin"} {
		if err := validateBundleOutput(directory, filepath.Join(canonical, name)); err == nil {
			t.Errorf("accepted protected destination %s", name)
		}
	}
	if err := validateBundleOutput(directory, filepath.Join(canonical, "local-reference.json")); err != nil {
		t.Fatal(err)
	}
}

type cancelAtBundlePhase struct {
	bytes.Buffer
	cancel context.CancelFunc
	phase  string
	status string
}

func (w *cancelAtBundlePhase) Write(data []byte) (int, error) {
	var progress struct{ Phase, Status string }
	if err := json.Unmarshal(data, &progress); err == nil && progress.Phase == w.phase && progress.Status == w.status {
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
	diagnostic := &cancelAtBundlePhase{cancel: cancel, phase: "static", status: "completed"}
	if code := RunContext(ctx, args, bytes.NewReader(nil), &output, diagnostic); code != 130 {
		t.Fatalf("exit %d: %s", code, diagnostic.String())
	}
	result := readStaticCombinedTest(t, output.Bytes())
	manifest := readBundleManifestTest(t, dir)
	if result.Status != "canceled" || manifest.Entries["static"].Sha256 == "" {
		t.Fatal("cancellation lost the published local stage")
	}
	assertBundleInvocation(t, dir, manifest, 1)
	bundle, err := engine.OpenBundle(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	stage, err := bundle.StaticStageContext(t.Context())
	if err != nil || stage == nil || bundle.Manifest.Entries["static"].Sha256 != manifest.Entries["static"].Sha256 || bundle.Manifest.AIInvocationSHA256 != "" {
		t.Fatal("canceled invocation left inconsistent static or AI artifacts", err)
	}
}

func TestBundleProtectsInputs(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cfg, calls := staticLocalProvider(t)
	args, dir := staticBundleArguments(t, cwd)
	before, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr := invokeStaticWorkflow(t, append(args, "--config", cfg, "--output", cfg)...)
	after, err := os.ReadFile(cfg)
	_, dirErr := os.Stat(dir)
	var diagnostic struct{ Phase string }
	if err := json.Unmarshal([]byte(stderr), &diagnostic); err != nil || diagnostic.Phase != "arguments" {
		t.Errorf("invalid bundle argument diagnostic %q: %v", stderr, err)
	}
	if code != 2 || calls.Load() != 0 || err != nil || !bytes.Equal(before, after) || !errors.Is(dirErr, os.ErrNotExist) {
		t.Errorf("exit %d, requests %d, input preserved %t, read %v, bundle %v, stderr %q", code, calls.Load(), bytes.Equal(before, after), err, dirErr, stderr)
	}
}

func TestCombinedBundleArchiveStatus(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cfg, calls := staticLocalProvider(t)
	args, bundleDir := staticBundleArguments(t, cwd)
	repo := args[2]
	if err := os.WriteFile(filepath.Join(repo, "broken.ts"), []byte("function (\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mixedGit(t, repo, "add", "broken.ts")
	mixedGit(t, repo, "commit", "-qm", "syntax error")
	args[8] = strings.TrimSpace(mixedGit(t, repo, "rev-parse", "HEAD"))
	archive := filepath.Join(cwd, "archive.json")
	args = append(args, "--config", cfg, "--archive-output", archive)
	manifest := invokeStaticBundle(t, cwd, 3, args...)
	if manifest.Status != "partial" || calls.Load() == 0 {
		t.Fatalf("status %s, requests %d", manifest.Status, calls.Load())
	}
	output, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	assertCombinedArchiveStatus(t, output)
	exportDir := filepath.Join(cwd, "public")
	invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", bundleDir, "--export-dir", exportDir)
	invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", exportDir, "--output", archive)
	output, err = os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	assertCombinedArchiveStatus(t, output)
}

func TestStaticExcludedPolicyIdentity(t *testing.T) {
	cwd := t.TempDir()
	args, _ := staticBundleArguments(t, cwd)
	var previous *engine.ArtifactBundle
	for i, toml := range []string{
		"exclude_path_prefixes = ['main.go']\nmax_file_lines = 10\n",
		"exclude_path_prefixes = ['main.go']\nmax_file_lines = 130\n",
		"max_file_lines = 130  # same effective limit\nexclude_path_prefixes = ['main.go']\n",
	} {
		runCWD := t.TempDir()
		writeStaticTestConfig(t, runCWD, toml)
		dir := filepath.Join(t.TempDir(), "bundle")
		request := append(append([]string{}, args[:10]...), dir, "--mode", "static")
		manifest := invokeStaticBundle(t, runCWD, 0, request...)
		bundle, err := engine.OpenBundle(dir, "")
		if err != nil {
			t.Fatal(err)
		}
		stage, err := bundle.StaticStageContext(t.Context())
		if err != nil || stage == nil || !stage.Report.PolicyApplied || stage.Report.CheckedFiles != 0 ||
			stage.Report.Policy == nil || stage.Report.Policy.Hash() != stage.Report.PolicySha256 {
			t.Fatalf("saved stage %+v: %v", stage, err)
		}
		if previous != nil {
			same := previous.StaticDigest == manifest.StaticDigest && previous.InvocationSha256 == manifest.InvocationSha256
			if same != (i == 2) {
				t.Errorf("same identity = %t for effective policy %q", same, toml)
			}
		}
		previous = &manifest
	}
}
