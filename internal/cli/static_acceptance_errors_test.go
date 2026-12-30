package cli

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func TestStaticCombinedFailureKeepsRedactedEvidence(t *testing.T) {
	const credential = "synthetic-provider-token-do-not-record"
	const literal = "synthetic-source-value-do-not-print"
	cwd := t.TempDir()
	writeStaticTestConfig(t, cwd, "duplicate_string_literals = 2\n")
	repo := staticTestRepository(t, map[string]string{"sample.go": "package sample\nvar first = \"" + literal +
		"\"\nvar second = \"" + literal + "\"\n// TODO document the example.\n"})
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		if request.Header.Get("Authorization") != "Bearer "+credential {
			t.Error("provider fixture did not receive the test credential")
		}
		writer.Header().Set("Content-Type", "application/json")
		writer.WriteHeader(http.StatusBadRequest)
		_, _ = writer.Write([]byte(`{"error":{"message":"Synthetic provider failure for token ` + credential + `"}}`))
	}))
	defer server.Close()
	code, out, diagnostic := runStaticTestCLI(t, cwd, "review", "--repo", repo, "--base", "HEAD^", "--no-fallback",
		"--provider", "openai-compatible", "--base-url", server.URL, "--model", "fixture", "--api-key", credential)
	if code != 4 || calls.Load() != 1 {
		t.Fatalf("provider failure returned exit %d with %d requests", code, calls.Load())
	}
	for _, marker := range []string{credential, literal} {
		if bytes.Contains(out, []byte(marker)) || strings.Contains(diagnostic, marker) {
			t.Fatal("report or diagnostics exposed synthetic private data")
		}
	}
	report := readStaticCombinedTest(t, out)
	if report.Static.CheckedFiles != 1 || len(report.StaticFindings) != 2 || report.Status != "failed" {
		t.Fatalf("provider failure lost the static findings: %+v", report.Static)
	}
	if testValue(report.StaticFindings[0].RuleID) != "DUPLICATE_STRING_LITERALS" || testValue(report.StaticFindings[1].RuleID) != "TODO_FIXME" {
		t.Fatalf("unexpected local findings: %+v", report.StaticFindings)
	}
}

func TestStaticReportUnwritableDestination(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "existing-file")
	const original = "preserve this existing file"
	if err := os.WriteFile(parent, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	var stdout, diagnostic bytes.Buffer
	report := staticanalysis.Result{Kind: "StaticReviewResult", Status: staticanalysis.Complete}
	code := writeReviewReport(t.Context(), report, filepath.Join(parent, "result.json"), &stdout, &diagnostic, 4096)
	if code != 5 || stdout.Len() != 0 || !strings.Contains(diagnostic.String(), "output could not be written") {
		t.Fatalf("exit %d, stdout %q, diagnostics %q", code, &stdout, &diagnostic)
	}
	data, err := os.ReadFile(parent)
	if err != nil || string(data) != original {
		t.Fatalf("failed output changed its parent: %v", err)
	}
}

func TestStaticCoverageExitPolicy(t *testing.T) {
	for _, tt := range []struct {
		name, bad, other string
		code             int
	}{
		{"evidence", "", "", 10},
		{"syntax first", "a.go", "z.js", 3},
		{"syntax last", "z.go", "a.js", 3},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			cfg, calls := staticLocalProvider(t)
			sources := map[string]string{"warning.ts": "try { run() } catch {}\n"}
			dynamic := tt.other
			if dynamic == "" {
				dynamic = "a.js"
			}
			sources[dynamic] = "function add(a, b) { return a + b }\n"
			if tt.bad != "" {
				sources[tt.bad] = "package sample\nfunc (\n"
			}
			repo := staticTestRepository(t, sources)
			code, out, diagnostic := invokeStaticWorkflow(t, "review", "--repo", repo, "--base", "HEAD^", "--config", cfg, "--stop-before-ai-on", "warning")
			report := readStaticCombinedTest(t, out)
			if code != tt.code || calls.Load() != 0 || testValue(report.AIReason) != "stopped_before_ai" || len(report.StaticFindings) != 1 {
				t.Errorf("exit %d, requests %d, result %+v, diagnostic %q", code, calls.Load(), report, diagnostic)
			}
		})
	}
}

func TestReviewExitCodeParity(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	bundleArgs, _ := staticBundleArguments(t, cwd)
	cfg, calls := staticLocalProvider(t)
	bad := filepath.Join(cwd, "malformed.json")
	if err := os.WriteFile(bad, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		flags []string
	}{
		{"missing profile", []string{"--config", filepath.Join(cwd, "missing.json")}},
		{"malformed profile", []string{"--config", bad}},
		{"unknown route", []string{"--config", cfg, "--profile", "unknown"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			native := append(append([]string{}, bundleArgs[:9]...), tc.flags...)
			bundle := append(append([]string{}, bundleArgs[:10]...), filepath.Join(t.TempDir(), "bundle"))
			bundle = append(bundle, tc.flags...)
			code, out, diagnostic := invokeStaticWorkflow(t, native...)
			if code != 2 || testValue(readStaticCombinedTest(t, out).AIReason) != "provider_configuration_failed" {
				t.Errorf("native exit %d, stderr %q", code, diagnostic)
			}
			code, out, diagnostic = invokeStaticWorkflow(t, bundle...)
			result := readStaticCombinedTest(t, out)
			manifest := readBundleManifestTest(t, bundle[10])
			if code != 2 || calls.Load() != 0 || testValue(result.AIReason) != "provider_configuration_failed" ||
				manifest.Entries["static"].Sha256 == "" {
				t.Errorf("bundle exit %d, requests %d, manifest %+v, stderr %q", code, calls.Load(), manifest, diagnostic)
			}
		})
	}
}
