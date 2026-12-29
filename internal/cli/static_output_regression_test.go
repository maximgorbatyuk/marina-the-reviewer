package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func TestStaticOutputAliasRejected(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"main.go": "package fixture\nfunc f() int { return 1 }\n"})
	configFile, calls := staticLocalProvider(t)
	dir := filepath.Join(cwd, "reports")
	alias := filepath.Join(cwd, "alias")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "review.json")
	code, _, stderr := invokeStaticWorkflow(t, "review", "--repo", repo, "--base", "HEAD^", "--config", configFile,
		"--output", path, "--events-file", filepath.Join(alias, "review.json"))
	_, statErr := os.Stat(path)
	if code != 2 || calls.Load() != 0 || !os.IsNotExist(statErr) {
		t.Fatalf("output alias: exit %d, requests %d, destination stat %v, stderr %q", code, calls.Load(), statErr, stderr)
	}
}

func TestSavedStaticRejectsRunCheckpointOutput(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	configFile, calls := staticLocalProvider(t)
	plan := savedStaticRegressionPlan(t, cwd, configFile)
	dir := filepath.Join(cwd, "run")
	path := filepath.Join(dir, "state.json")
	code, _, stderr := invokeStaticWorkflow(t, "run", "--input", plan, "--config", configFile, "--run-dir", dir, "--output", path)
	data, readErr := os.ReadFile(path)
	if code != 2 || calls.Load() != 0 || !os.IsNotExist(readErr) {
		var wire struct{ Kind string }
		_ = json.Unmarshal(data, &wire)
		t.Fatalf("output to state: exit %d, requests %d, state read %v, state kind %q, stderr %q", code, calls.Load(), readErr, wire.Kind, stderr)
	}
}

func TestSavedStaticRetainedOnMissingCredentialOverride(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	configFile, calls := staticLocalProvider(t)
	plan := savedStaticRegressionPlan(t, cwd, configFile)
	code, out, stderr := invokeStaticWorkflow(t, "run", "--input", plan, "--config", configFile,
		"--api-key-file", filepath.Join(cwd, "missing"))
	if code != 2 || calls.Load() != 0 || len(out) == 0 {
		t.Fatalf("missing credential: exit %d, requests %d, stdout %d bytes, stderr %q", code, calls.Load(), len(out), stderr)
	}
	combined := readStaticCombinedTest(t, out)
	if combined.AIReason != "provider_configuration_failed" || len(combined.Static.Findings) != 1 || len(combined.AI) != 0 {
		t.Fatalf("missing credential result: reason %q, static findings %d, AI bytes %d", combined.AIReason, len(combined.Static.Findings), len(combined.AI))
	}
}

func savedStaticRegressionPlan(t *testing.T, cwd, configFile string) string {
	t.Helper()
	repo := staticTestRepository(t, map[string]string{"main.go": "package fixture\nfunc f() int { return 1 } // " + strings.Repeat("x", 130) + "\n"})
	snapshot := filepath.Join(cwd, "snapshot.json")
	plan := filepath.Join(cwd, "plan.json")
	code, _, stderr := invokeStaticWorkflow(t, "prepare", "--repo", repo, "--base", "HEAD^", "--output", snapshot)
	if code != 0 {
		t.Fatalf("prepare exit %d, stderr %q", code, stderr)
	}
	code, _, stderr = invokeStaticWorkflow(t, "plan", "--mode", "all", "--input", snapshot, "--output", plan, "--config", configFile)
	if code != 0 {
		t.Fatalf("plan exit %d, stderr %q", code, stderr)
	}
	return plan
}

func TestCombinedStaticPublishesWhenCanceledAtOutput(t *testing.T) {
	for check := 1; check <= 5; check++ {
		ctx, cancel := context.WithCancel(t.Context())
		interrupted := &cancelAtReportCheck{Context: ctx, cancel: cancel, remaining: check}
		var out, stderr bytes.Buffer
		stage := &engine.StaticStage{Report: staticanalysis.Result{Kind: "StaticReviewResult", Status: staticanalysis.Complete}}
		code := writeCombinedReview(interrupted, stage, nil, "execution_failed", arguments{}, &out, &stderr)
		wantCode := 0
		if ctx.Err() != nil {
			wantCode = 130
		}
		cancel()
		if code != wantCode || out.Len() == 0 {
			t.Fatalf("cancellation at check %d: exit %d, want %d, stdout %d bytes, stderr %q", check, code, wantCode, out.Len(), stderr.String())
		}
		report := readStaticCombinedTest(t, out.Bytes())
		if check == 1 && (report.Status != "canceled" || report.AIReason != "canceled") {
			t.Fatalf("canceled result status %q, reason %q", report.Status, report.AIReason)
		}
	}
}

type cancelAtReportCheck struct {
	context.Context
	cancel    context.CancelFunc
	remaining int
}

func (c *cancelAtReportCheck) Err() error {
	c.remaining--
	if c.remaining == 0 {
		c.cancel()
	}
	return c.Context.Err()
}

func TestSavedStaticProtectsCurrentSettingsFromOutput(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	configFile, calls := staticLocalProvider(t)
	plan := savedStaticRegressionPlan(t, cwd, configFile)
	const settings = "max_line_length = 45\n"
	path := writeStaticTestConfig(t, cwd, settings)
	code, _, stderr := invokeStaticWorkflow(t, "run", "--input", plan, "--config", configFile, "--output", path)
	data, err := os.ReadFile(path)
	if code != 2 || calls.Load() != 0 || err != nil || string(data) != settings {
		t.Fatalf("static config output: exit %d, requests %d, settings unchanged %t, read error %v, stderr %q",
			code, calls.Load(), string(data) == settings, err, stderr)
	}
}

func TestSavedStaticProtectsImplicitCheckpointOnBadKey(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	configFile, calls := staticLocalProvider(t)
	plan := savedStaticRegressionPlan(t, cwd, configFile)
	data, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct{ RunID string }
	if err := json.Unmarshal(data, &saved); err != nil || saved.RunID == "" {
		t.Fatalf("read run ID: %v", err)
	}
	code, _, stderr := invokeStaticWorkflow(t, "run", "--input", plan, "--config", configFile)
	if code != 0 || calls.Load() != 1 {
		t.Fatalf("initial run: exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
	}
	checkpoint := filepath.Join(cwd, "review-run", saved.RunID, "state.json")
	before, err := os.ReadFile(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	code, _, stderr = invokeStaticWorkflow(t, "run", "--input", plan, "--config", configFile, "--api-key-file", filepath.Join(cwd, "missing"), "--output", checkpoint)
	after, err := os.ReadFile(checkpoint)
	if code != 2 || calls.Load() != 1 || err != nil || !bytes.Equal(before, after) {
		t.Fatalf("implicit checkpoint: exit %d, requests %d, state unchanged %t, read error %v, stderr %q", code, calls.Load(), bytes.Equal(before, after), err, stderr)
	}
}
