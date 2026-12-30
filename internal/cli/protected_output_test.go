package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

const testFileCredential = "synthetic-file-token"

func TestStaticBranchRegionsStopBeforeProviderSetup(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg, calls := staticLocalProvider(t)
	computed := `class A { [true ? (false ? "a" : "b") : "c"] = 1; }` + "\n"
	java := "enum A { V(true ? (false ? 2 : 3) : 4); A(int x) {} }\n"
	for path, source := range map[string]string{"a.js": computed, "a.ts": computed, "A.java": java} {
		t.Run(path, func(t *testing.T) {
			repo := staticTestRepository(t, map[string]string{path: source})
			code, out, stderr := invokeStaticWorkflow(t, "review", "--repo", repo, "--base", "HEAD^", "--config", cfg, "--stop-before-ai-on", "warning")
			result := readStaticCombinedTest(t, out)
			if code != 10 || testValue(result.AIReason) != "stopped_before_ai" || len(result.StaticFindings) != 1 {
				t.Fatalf("exit %d, reason %q, findings %+v, stderr %q", code, testValue(result.AIReason), result.StaticFindings, stderr)
			}
			f := result.StaticFindings[0]
			if testValue(f.Location.Path) != path || testValue(f.RuleID) != string(staticanalysis.NestedTernaryOperator) {
				t.Errorf("unexpected finding %+v", f)
			}
		})
	}
	if calls.Load() != 0 {
		t.Errorf("requests %d", calls.Load())
	}
}

func TestReviewProtectsFileCredentialsBeforeReportingErrors(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cfg, calls := staticLocalProvider(t)
	setTestFileCredential(t, cfg, "key")
	repo := staticTestRepository(t, map[string]string{"source.go": "package sample\nfunc run() {}\n"})
	args := []string{"review", "--repo", repo, "--base", "HEAD^", "--config", cfg, "--task-file", "missing.json"}
	code, out, stderr := invokeStaticWorkflow(t, append(args, "--output", "key")...)
	assertPreservedOutput(t, "key", []byte(testFileCredential), code, out, stderr)
	code, out, stderr = invokeStaticWorkflow(t, append(args, "--output", "report.json")...)
	report, err := os.ReadFile("report.json")
	if code != 2 || len(out) != 0 || calls.Load() != 0 || err != nil || testValue(readStaticCombinedTest(t, report).AIReason) != "task_invalid" {
		t.Fatalf("exit %d, requests %d, report error %v, stderr %q", code, calls.Load(), err, stderr)
	}
}

func TestBundleRejectsHardlinkedWriterLock(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	args, bundle := staticBundleArguments(t, cwd)
	cfg, calls := staticLocalProvider(t)
	setTestFileCredential(t, cfg, "key")
	if err := os.Mkdir(bundle, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link("key", filepath.Join(bundle, "writer.lock")); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := invokeStaticWorkflow(t, append(args, "--config", cfg)...)
	assertPreservedOutput(t, "key", []byte(testFileCredential), code, out, stderr)
	if calls.Load() != 0 {
		t.Fatalf("requests %d", calls.Load())
	}
}

func TestArchiveProtectsSavedFileCredentials(t *testing.T) {
	for _, layout := range []string{"--run-dir", "--artifacts-dir"} {
		t.Run(layout, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)
			cfg, calls := staticLocalProvider(t)
			args, bundle := staticBundleArguments(t, cwd)
			if layout == "--run-dir" {
				args[9] = layout
			}
			if err := os.WriteFile("key", []byte(testFileCredential), 0600); err != nil {
				t.Fatal(err)
			}
			code, _, stderr := invokeStaticWorkflow(t, append(args, "--config", cfg, "--api-key-file", "key")...)
			if code != 0 || calls.Load() != 1 {
				t.Fatalf("review exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
			}
			code, out, stderr := invokeStaticWorkflow(t, "archive", layout, bundle, "--output", "key")
			assertPreservedOutput(t, "key", []byte(testFileCredential), code, out, stderr)
			if layout == "--artifacts-dir" {
				code, out, stderr = invokeStaticWorkflow(t, "archive", layout, bundle, "--export-dir", "key")
				assertPreservedOutput(t, "key", []byte(testFileCredential), code, out, stderr)
			}
			if calls.Load() != 1 {
				t.Fatalf("archive increased requests to %d", calls.Load())
			}
		})
	}
}

func TestArchiveProtectsProfileFileCredentials(t *testing.T) {
	for _, layout := range []string{"--run-dir", "--artifacts-dir"} {
		t.Run(layout, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)
			cfg, calls := staticLocalProvider(t)
			setTestFileCredential(t, cfg, "key")
			args, store := staticBundleArguments(t, cwd)
			args[9] = layout
			code, _, stderr := invokeStaticWorkflow(t, append(args, "--config", cfg)...)
			if code != 0 || calls.Load() != 1 {
				t.Fatalf("review exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
			}
			if err := os.Link("key", "hard-link"); err != nil {
				t.Fatal(err)
			}
			for _, useDefault := range []bool{false, true} {
				output, args := "key", []string{"archive", layout, store}
				if useDefault {
					t.Setenv("MARINADOREVIEW_CONFIG", cfg)
					output = "hard-link"
				} else {
					args = append(args, "--config", cfg)
				}
				code, out, stderr := invokeStaticWorkflow(t, append(args, "--output", output)...)
				assertPreservedOutput(t, output, []byte(testFileCredential), code, out, stderr)
			}
			t.Setenv("MARINADOREVIEW_CONFIG", filepath.Join(cwd, "missing.json"))
			code, _, stderr = invokeStaticWorkflow(t, "archive", layout, store, "--output", "archive.json")
			if code != 0 || calls.Load() != 1 {
				t.Fatalf("offline archive exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
			}
		})
	}
}

func TestReviewIgnoresAnUnneededCyclicFileCredential(t *testing.T) {
	t.Chdir(t.TempDir())
	repo := staticTestRepository(t, map[string]string{"a.go": "package sample\nfunc run() {}\n"})
	cfg, calls := staticLocalProvider(t)
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	other := `"other":{"baseUrl":"http://127.0.0.1:1","model":"fixture","apiKeyFile":"loop"},`
	data = bytes.Replace(data, []byte(`"profiles":{`), []byte(`"profiles":{`+other), 1)
	if err = os.WriteFile(cfg, data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"loop", "loop-alias"} {
		if err = os.Symlink("loop", name); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"review", "--repo", repo, "--base", "HEAD^", "--config", cfg}
	for _, mode := range []string{"static", "ai"} {
		code, out, stderr := invokeStaticWorkflow(t, append(args, "--mode", mode, "--output", "safe.json")...)
		if code != 0 || len(out) != 0 || stderr != "" {
			t.Errorf("%s exit %d, stdout %q, stderr %q", mode, code, out, stderr)
		}
	}
	for _, path := range []string{"loop", "loop-alias"} {
		code, out, stderr := invokeStaticWorkflow(t, append(args, "--mode", "static", "--output", path)...)
		target, err := os.Readlink(path)
		if code != 2 || len(out) != 0 || err != nil || target != "loop" {
			t.Errorf("%s exit %d, link target %q, stderr %q", path, code, target, stderr)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("requests %d", calls.Load())
	}
}

func TestReviewProtectsLiteralDashInputs(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cfg, calls := staticLocalProvider(t)
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("-", data, 0600); err != nil {
		t.Fatal(err)
	}
	repo := staticTestRepository(t, map[string]string{"source.go": "package sample\nfunc run() {}\n"})
	args := []string{"review", "--repo", repo, "--base", "HEAD^", "--output", "./-", "--config"}
	code, out, stderr := invokeStaticWorkflow(t, append(args, "-")...)
	assertPreservedOutput(t, "-", data, code, out, stderr)
	setTestFileCredential(t, cfg, "-")
	code, out, stderr = invokeStaticWorkflow(t, append(args, cfg)...)
	assertPreservedOutput(t, "-", []byte(testFileCredential), code, out, stderr)
	if calls.Load() != 0 {
		t.Fatalf("requests %d", calls.Load())
	}
}

func TestBundleExportUsesTheCheckedDestination(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	args, bundle := staticBundleArguments(t, cwd)
	invokeStaticBundle(t, cwd, 0, append(args, "--mode", "static")...)
	destination := filepath.Join(cwd, "destination")
	args[10] = destination
	invokeStaticBundle(t, cwd, 0, append(args, "--mode", "static")...)
	manifest := filepath.Join(destination, "bundle.json")
	before, err := os.ReadFile(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll("other/sub", 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other/sub", "alias"); err != nil {
		t.Fatal(err)
	}
	archive := []string{"archive", "--artifacts-dir", bundle, "--export-dir"}
	invokeStaticBundle(t, cwd, 0, append(archive, "alias/../destination")...)
	after, err := os.ReadFile(manifest)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("existing bundle changed, read error %v", err)
	}
	invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", "other/destination")
	code, _, stderr := invokeStaticWorkflow(t, append(archive, "alias/../destination")...)
	if code == 0 || !strings.Contains(stderr, "new destination") {
		t.Fatalf("existing export accepted, exit %d, stderr %q", code, stderr)
	}
	invokeStaticBundle(t, cwd, 0, append(archive, "fresh/nested")...)
	invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", "fresh/nested")
}

func TestReviewSkipsAnUnneededCyclicStaticConfig(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	policy := filepath.Join(".marinadoreview", "config.toml")
	if err := os.Mkdir(filepath.Dir(policy), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("config.toml", policy); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(policy, "policy-alias"); err != nil {
		t.Fatal(err)
	}
	unsupported := staticTestRepository(t, map[string]string{"a.py": "print(1)\n"})
	supported := staticTestRepository(t, map[string]string{"a.go": "package sample\nfunc run() {}\n"})
	cfg, calls := staticLocalProvider(t)
	for _, tc := range []struct{ mode, repo string }{{"static", unsupported}, {"ai", supported}} {
		code, out, stderr := invokeStaticWorkflow(t, "review", "--mode", tc.mode, "--repo", tc.repo, "--base", "HEAD^", "--config", cfg, "--output", "report.json")
		if code != 0 || len(out) != 0 || len(stderr) != 0 {
			t.Errorf("%s exit %d, stdout %q, stderr %q", tc.mode, code, out, stderr)
		}
	}
	for _, tc := range []struct{ repo, output string }{{unsupported, policy}, {unsupported, "policy-alias"}, {supported, "report.json"}} {
		code, out, stderr := invokeStaticWorkflow(t, "review", "--mode", "static", "--repo", tc.repo, "--base", "HEAD^", "--output", tc.output)
		if code != 2 || len(out) != 0 || !strings.Contains(stderr, "config.toml") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out, stderr)
		}
	}
	if calls.Load() != 1 {
		t.Errorf("requests %d", calls.Load())
	}
}

func TestBundleSkipsAnUnneededCyclicStaticConfig(t *testing.T) {
	cwd := t.TempDir()
	policy := writeStaticTestConfig(t, cwd, "max_line_length = 40\n")
	if err := os.Remove(policy); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Base(policy), policy); err != nil {
		t.Fatal(err)
	}
	repo := staticTestRepository(t, map[string]string{"a.py": "print(1)\n"})
	base := strings.TrimSpace(mixedGit(t, repo, "rev-parse", "HEAD^"))
	head := strings.TrimSpace(mixedGit(t, repo, "rev-parse", "HEAD"))
	args := []string{"review", "--repo", repo, "--base-sha", base, "--start-sha", base, "--head-sha", head, "--artifacts-dir", "bundle", "--mode", "static", "--output", "other.json"}
	manifest := invokeStaticBundle(t, cwd, 0, args...)
	if manifest.Status != "skipped" {
		t.Errorf("status %q", manifest.Status)
	}
	invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", "bundle", "--export-dir", "public")
	aiArgs, _ := staticBundleArguments(t, cwd)
	cfg, calls := staticLocalProvider(t)
	manifest = invokeStaticBundle(t, cwd, 0, append(aiArgs, "--mode", "ai", "--config", cfg, "--output", "ai.json")...)
	if manifest.Status != "complete" || calls.Load() != 1 {
		t.Errorf("AI status %q, requests %d", manifest.Status, calls.Load())
	}
}

func setTestFileCredential(t *testing.T, cfg, name string) {
	t.Helper()
	data, err := os.ReadFile(cfg)
	if err != nil {
		t.Fatal(err)
	}
	data = bytes.Replace(data, []byte(`"apiKeyEnv":"MTR_STATIC_LOCAL_KEY"`), []byte(`"apiKeyFile":"`+name+`"`), 1)
	if err = os.WriteFile(cfg, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(name, []byte(testFileCredential), 0600); err != nil {
		t.Fatal(err)
	}
}

func assertPreservedOutput(t *testing.T, path string, want []byte, code int, out []byte, stderr string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if code != 2 || len(out) != 0 || err != nil || !bytes.Equal(data, want) || strings.Contains(stderr, testFileCredential) {
		t.Fatalf("exit %d, stdout length %d, file preserved %t, stderr %q", code, len(out), err == nil && bytes.Equal(data, want), stderr)
	}
}
