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
	if testValue(combined.AIReason) != "provider_configuration_failed" || len(combined.StaticFindings) != 1 || combined.AI != nil {
		t.Fatalf("missing credential result: reason %q, static findings %d, AI present %t", testValue(combined.AIReason), len(combined.StaticFindings), combined.AI != nil)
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
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var out, stderr bytes.Buffer
	stage := &engine.StaticStage{Mode: engine.ModeAll, Report: staticanalysis.Result{Kind: "StaticReviewResult", Status: staticanalysis.Complete}}
	if code := writeAllReview(ctx, stage, nil, nil, "execution_failed", arguments{}, &out, &stderr); code != 0 {
		t.Fatalf("could not write the canceled result: %d, %s", code, stderr.String())
	}
	report := readStaticCombinedTest(t, out.Bytes())
	if report.Status != "canceled" || testValue(report.AIReason) != "canceled" {
		t.Fatalf("canceled result status %q, reason %q", report.Status, testValue(report.AIReason))
	}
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

func TestReviewProtectsInputs(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"main.go": "package fixture\nfunc f() {}\n"})
	cfg, calls := staticLocalProvider(t)
	snapshot := filepath.Join(cwd, "snapshot.json")
	if code, _, stderr := invokeStaticWorkflow(t, "prepare", "--repo", repo, "--base", "HEAD^", "--output", snapshot); code != 0 {
		t.Fatalf("prepare exit %d, stderr %q", code, stderr)
	}
	badConfig := filepath.Join(cwd, "bad.json")
	if err := os.WriteFile(badConfig, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, path string
		args       []string
	}{
		{"snapshot", snapshot, []string{"plan", "--mode", "all", "--input", snapshot, "--config", "missing.json"}},
		{"provider", cfg, []string{"review", "--repo", repo, "--base", "HEAD^", "--config", cfg}},
		{"static", cfg, []string{"review", "--repo", repo, "--base", "HEAD^", "--config", cfg, "--mode", "static"}},
		{"bad provider", badConfig, []string{"review", "--repo", repo, "--base", "HEAD^", "--config", badConfig}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, err := os.ReadFile(tc.path)
			if err != nil {
				t.Fatal(err)
			}
			code, _, stderr := invokeStaticWorkflow(t, append(tc.args, "--output", tc.path)...)
			after, err := os.ReadFile(tc.path)
			if code != 2 || calls.Load() != 0 || err != nil || !bytes.Equal(before, after) {
				t.Errorf("exit %d, requests %d, input preserved %t, read %v, stderr %q", code, calls.Load(), bytes.Equal(before, after), err, stderr)
			}
			if err := os.WriteFile(tc.path, before, 0600); err != nil {
				t.Fatal(err)
			}
			calls.Store(0)
		})
	}
}

func TestAllReviewCommandsProtectLocalPolicy(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cfg, calls := staticLocalProvider(t)
	data := "max_file_lines = 100\n"
	policy := writeStaticTestConfig(t, cwd, data)
	bundle, dir := staticBundleArguments(t, cwd)
	repo := bundle[2]
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"prepare", []string{"prepare", "--repo", repo, "--base", "HEAD^"}},
		{"AI review", []string{"review", "--repo", repo, "--base", "HEAD^", "--mode", "ai", "--config", cfg}},
		{"bundle review", bundle},
		{"archive run", []string{"archive", "--run-dir", "missing"}},
		{"archive bundle", []string{"archive", "--artifacts-dir", dir}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, _, diagnostic := invokeStaticWorkflow(t, append(tc.args, "--output", policy)...)
			actual, err := os.ReadFile(policy)
			if code != 2 || calls.Load() != 0 || err != nil || string(actual) != data {
				t.Errorf("exit %d, requests %d, policy preserved %t, read %v, stderr %q", code, calls.Load(), string(actual) == data, err, diagnostic)
			}
			if err := os.WriteFile(policy, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			calls.Store(0)
		})
	}
}

func TestReviewProtectsRunDirectoryBeforeInference(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cfg, calls := staticLocalProvider(t)
	repo := staticTestRepository(t, map[string]string{"main.go": "package fixture\nfunc f() {}\n"})
	dir := filepath.Join(cwd, "reserved", "run")
	code, _, diagnostic := invokeStaticWorkflow(t, "review", "--repo", repo, "--base", "HEAD^", "--config", cfg,
		"--run-dir", dir, "--output", filepath.Dir(dir))
	_, err := os.Stat(filepath.Dir(dir))
	if code != 2 || calls.Load() != 0 || !os.IsNotExist(err) {
		t.Fatalf("exit %d, HTTP %d, directory stat %v, stderr %q", code, calls.Load(), err, diagnostic)
	}
}

func TestReviewOutputFailureDoesNotBecomeInputConflict(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"main.go": "package fixture\nfunc f() {}\n"})
	blocker := filepath.Join(cwd, "existing")
	if err := os.WriteFile(blocker, []byte("kept"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, diagnostic := invokeStaticWorkflow(t, "review", "--mode", "static", "--repo", repo, "--base", "HEAD^",
		"--output", filepath.Join(blocker, "result.json"))
	if code != 5 || len(out) != 0 || !strings.Contains(diagnostic, "output could not be written") {
		t.Errorf("exit %d, stdout %d bytes, diagnostic %q", code, len(out), diagnostic)
	}
}
