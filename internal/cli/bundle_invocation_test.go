package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestBundleRecoversInterruptedAIInvocationCommit(t *testing.T) {
	cwd := t.TempDir()
	policy := writeStaticTestConfig(t, cwd, "max_line_length = 30\n")
	args, dir := staticBundleArguments(t, cwd)
	args = append(args, "--mode", "all")
	stage := invokeStaticBundle(t, cwd, 2, append(args, "--config", filepath.Join(cwd, "missing-provider.json"))...)
	staticInvocation := assertBundleInvocation(t, dir, stage, 1)

	config, calls := staticLocalProvider(t)
	args = append(args, "--config", config)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	diagnostic := &cancelAtBundlePhase{cancel: cancel, phase: phaseAnalysis, status: statusStarted}
	var output bytes.Buffer
	t.Chdir(cwd)
	if code := RunContext(ctx, args, bytes.NewReader(nil), &output, diagnostic); code != 130 || calls.Load() != 0 {
		t.Fatalf("expected cancellation before planning: %d: %s", code, diagnostic)
	}
	var saved engine.ArtifactBundle
	if err := json.Unmarshal(output.Bytes(), &saved); err != nil || saved.AIInvocationSHA256 == "" || saved.Entries["plan"].Sha256 != "" {
		t.Fatalf("expected committed AI identity without a plan: %v", err)
	}
	aiInvocation := assertBundleInvocation(t, dir, saved, 2)
	// A process exit between manifest and file publication leaves the static bytes in place.
	if err := os.WriteFile(filepath.Join(dir, "invocation.json"), staticInvocation, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(policy, []byte("invalid TOML = ["), 0600); err != nil {
		t.Fatal(err)
	}
	resumed := invokeStaticBundle(t, cwd, 0, args...)
	if calls.Load() != 1 || resumed.RunID != stage.RunID || resumed.PassID != stage.PassID ||
		resumed.Entries["static"].Sha256 != stage.Entries["static"].Sha256 ||
		!bytes.Equal(aiInvocation, assertBundleInvocation(t, dir, resumed, 2)) {
		t.Fatal("resuming did not reuse the saved static stage and AI identity")
	}
}

func TestBundleMigratesLegacyCombinedInvocation(t *testing.T) {
	cwd := t.TempDir()
	config, calls := staticLocalProvider(t)
	args, dir := staticBundleArguments(t, cwd)
	args = append(args, "--config", config)
	first := invokeStaticBundle(t, cwd, 0, args...)
	aiInvocation := assertBundleInvocation(t, dir, first, 2)
	bundle, err := engine.OpenBundle(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(struct {
		Mode                                        engine.ReviewMode
		Repository, Base, Start, Head, StaticDigest string
		Policy                                      engine.BundleResourcePolicy
	}{first.Mode, first.RepositorySHA256, first.BaseSha, first.StartSha, first.HeadSha, first.StaticDigest, first.ResourcePolicy})
	if err != nil {
		t.Fatal(err)
	}
	bundle.Manifest.InvocationSha256 = review.Hash("static-bundle-v1\n" + string(legacy))
	if err = bundle.SaveManifest(); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(filepath.Join(dir, "invocation.json"), filepath.Join(dir, "ai-invocation.json")); err != nil {
		t.Fatal(err)
	}
	exportDir := filepath.Join(cwd, "public")
	invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", dir, "--export-dir", exportDir)
	exported := invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", exportDir)
	assertBundleInvocation(t, exportDir, exported, 2)
	resumed := invokeStaticBundle(t, cwd, 0, args...)
	if calls.Load() != 1 || first.PlanHash != resumed.PlanHash || first.Entries["result"].Sha256 != resumed.Entries["result"].Sha256 ||
		!bytes.Equal(aiInvocation, assertBundleInvocation(t, dir, resumed, 2)) {
		t.Fatal("legacy migration changed saved review results or repeated inference")
	}
}
