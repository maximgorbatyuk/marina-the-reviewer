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
	if report.Static.CheckedFiles != 1 || len(report.Static.Findings) != 2 || report.Status != "failed" {
		t.Fatalf("provider failure lost the static findings: %+v", report.Static)
	}
	if report.Static.Findings[0].RuleID != "DUPLICATE_STRING_LITERALS" || report.Static.Findings[1].RuleID != "TODO_FIXME" {
		t.Fatalf("unexpected local findings: %+v", report.Static.Findings)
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
	code := writeStaticReport(t.Context(), report, filepath.Join(parent, "result.json"), &stdout, &diagnostic, 4096)
	if code != 5 || stdout.Len() != 0 || !strings.Contains(diagnostic.String(), "output could not be written") {
		t.Fatalf("exit %d, stdout %q, diagnostics %q", code, &stdout, &diagnostic)
	}
	data, err := os.ReadFile(parent)
	if err != nil || string(data) != original {
		t.Fatalf("failed output changed its parent: %v", err)
	}
}
