package cli

import (
	"bytes"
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

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/reviewoutput"
)

func TestStaticReviewProcess(t *testing.T) {
	if os.Getenv("MARINADOREVIEW_STATIC_TEST_PROCESS") != "1" {
		return
	}
	separator := slices.Index(os.Args, "--")
	if separator < 0 {
		os.Exit(2)
	}
	os.Exit(RunContext(t.Context(), os.Args[separator+1:], os.Stdin, os.Stdout, os.Stderr))
}

func runStaticTestCLI(t *testing.T, cwd string, args ...string) (int, []byte, string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], append([]string{"-test.run=^TestStaticReviewProcess$", "--"}, args...)...)
	cmd.Dir = cwd
	cmd.Env = append(cmd.Environ(), "MARINADOREVIEW_STATIC_TEST_PROCESS=1")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err == nil {
		return 0, out, stderr.String()
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return exit.ExitCode(), out, stderr.String()
}

func staticTestRepository(t *testing.T, sources map[string]string) string {
	t.Helper()
	return staticTestRepositoryPair(t, nil, sources)
}

func staticTestRepositoryPair(t *testing.T, before, after map[string]string) string {
	t.Helper()
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		options := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.autocrlf=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}
		cmd := exec.CommandContext(t.Context(), "git", append(options, args...)...)
		cmd.Dir = repo
		for _, value := range os.Environ() {
			if !strings.HasPrefix(value, "GIT_") {
				cmd.Env = append(cmd.Env, value)
			}
		}
		cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(name string, sources map[string]string) {
		t.Helper()
		for path, source := range sources {
			if err := os.WriteFile(filepath.Join(repo, path), []byte(source), 0600); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "--all")
		git("commit", "-qm", name, "--allow-empty")
	}
	git("init", "-q")
	commit("base", before)
	commit("head", after)
	return repo
}

func writeStaticTestConfig(t *testing.T, cwd, config string) string {
	t.Helper()
	dir := filepath.Join(cwd, ".marinadoreview")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(path, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

type staticTestResult struct {
	Kind         string
	Status       string
	Reason       string
	CheckedFiles int
	Findings     []struct {
		Path     string
		RuleID   string
		Severity string
	}
}

func decodeStaticTestResult(t *testing.T, out []byte) reviewoutput.Result {
	t.Helper()
	result := decodeNativeTest(t, out)
	if result.Mode != "static" || result.Static == nil {
		t.Fatalf("expected static result: %q", result.Mode)
	}
	return result
}

func TestStaticConfigCWD(t *testing.T) {
	repo := staticTestRepository(t, map[string]string{"example.go": "package example\n// " + strings.Repeat("é", 35) + "\n"})
	writeStaticTestConfig(t, repo, "max_line_length = 2\n")
	configured := t.TempDir()
	configPath := writeStaticTestConfig(t, configured, "max_line_length = 30\n")
	nested := filepath.Join(configured, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	args := []string{"review", "--mode", "static", "--repo", repo, "--base", "HEAD^", "--config", filepath.Join(configured, "unavailable-provider.json")}
	var original []byte
	for _, tc := range []struct {
		name string
		cwd  string
		want int
	}{{"local", configured, 1}, {"no-parent-search", nested, 0}, {"no-repository-search", t.TempDir(), 0}, {"repeat", configured, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			code, out, stderr := runStaticTestCLI(t, tc.cwd, args...)
			if code != 0 || stderr != "" {
				t.Fatalf("exit %d, stderr %q", code, stderr)
			}
			result := decodeStaticTestResult(t, out)
			if result.Status != "complete" || result.Static.CheckedFiles != 1 || len(result.StaticFindings) != tc.want {
				t.Fatalf("unexpected static result: %+v", result)
			}
			if tc.want == 0 {
				if _, err := os.Stat(filepath.Join(tc.cwd, ".marinadoreview")); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("review created the configuration directory: %v", err)
				}
				return
			}
			if testValue(result.StaticFindings[0].RuleID) != "MAX_LINE_LENGTH" {
				t.Fatalf("unexpected finding: %+v", result.StaticFindings[0])
			}
			if original == nil {
				original = out
			} else if !bytes.Equal(out, original) {
				t.Fatal("the same source and policy produced a different report")
			}
		})
	}
	if err := os.Remove(configPath); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := runStaticTestCLI(t, configured, args...)
	if code != 0 || len(decodeStaticTestResult(t, out).StaticFindings) != 0 {
		t.Fatalf("removed configuration: exit %d, stderr %q", code, stderr)
	}
}

func TestStaticReviewOffline(t *testing.T) {
	long := "// " + strings.Repeat("x", 125) + "\n"
	repo := staticTestRepository(t, map[string]string{
		"demo.go": "package demo\n" + long, "Demo.java": long, "Demo.cs": long + "class Demo {}\n",
		"demo.rs": long, "demo.tsx": long, "demo.jsx": long, "unknown.py": long + " ",
	})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "unexpected provider call", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	args := []string{"review", "--mode", "static", "--repo", repo, "--base", "HEAD^", "--base-url", server.URL, "--model", "fixture"}
	code, out, stderr := runStaticTestCLI(t, t.TempDir(), args...)
	if code != 0 || stderr != "" || calls.Load() != 0 {
		t.Fatalf("offline review exit %d, stderr %q, requests %d", code, stderr, calls.Load())
	}
	result := decodeStaticTestResult(t, out)
	if result.Status != "complete" || result.Static.CheckedFiles != 6 || len(result.StaticFindings) != 6 {
		t.Fatalf("unexpected mixed report: %+v", result)
	}
	for _, finding := range result.StaticFindings {
		if testValue(finding.Location.Path) == "unknown.py" || testValue(finding.RuleID) != "MAX_LINE_LENGTH" {
			t.Fatalf("unexpected finding: %+v", finding)
		}
	}

	bad := t.TempDir()
	writeStaticTestConfig(t, bad, "private_marker_that_must_not_leak = [\n")
	code, out, stderr = runStaticTestCLI(t, bad, args...)
	if code != 2 || len(out) != 0 || calls.Load() != 0 || !strings.Contains(stderr, "config.toml") || strings.Contains(stderr, "private_marker") {
		t.Fatalf("invalid config exit %d, stdout %q, stderr %q, requests %d", code, out, stderr, calls.Load())
	}
	unknown := staticTestRepository(t, map[string]string{"unknown.py": long + " "})
	code, out, stderr = runStaticTestCLI(t, bad, "review", "--mode", "static", "--repo", unknown, "--base", "HEAD^")
	if code != 0 || stderr != "" {
		t.Fatalf("unsupported-only exit %d, stderr %q", code, stderr)
	}
	result = decodeStaticTestResult(t, out)
	if result.Status != "skipped" || testValue(result.Static.Reason) != "unsupported_language" || result.Static.CheckedFiles != 0 || len(result.StaticFindings) != 0 {
		t.Fatalf("unsupported-only report: %+v", result)
	}
}
