package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func TestStaticReviewOutputsSurviveAIRequestFailure(t *testing.T) {
	for _, tc := range []struct {
		name   string
		bundle bool
		cancel bool
	}{
		{name: "review HTTP error"},
		{name: "bundle HTTP error", bundle: true},
		{name: "review canceled request", cancel: true},
		{name: "bundle canceled request", bundle: true, cancel: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)
			writeStaticTestConfig(t, cwd, "max_line_length = 30\nseverity.max_line_length = 'warning'\n")
			args, bundleDir := staticBundleArguments(t, cwd)
			if !tc.bundle {
				args = args[:len(args)-2]
			}
			for _, opener := range []string{"open", "xdg-open"} {
				if err := os.WriteFile(filepath.Join(cwd, opener), []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", cwd+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("MTR_STATIC_FAILURE_TOKEN", "fake-test-token")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.cancel {
					cancel()
				}
				http.Error(w, "fixture unavailable", http.StatusBadGateway)
			}))
			defer provider.Close()
			config := filepath.Join(cwd, "provider.json")
			data := `{"version":1,"routing":{"primary":"local"},"profiles":{"local":{"baseUrl":"` + provider.URL + `","model":"fixture","apiKeyEnv":"MTR_STATIC_FAILURE_TOKEN","contextLength":65536,"maximumAttempts":1}}}`
			if err := os.WriteFile(config, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(cwd, "result.json")
			args = append(args, "--config", config, "--no-fallback", "--output", output, "--with-ui")
			var stdout, stderr bytes.Buffer
			wantCode, wantStatus := 4, "failed"
			if tc.cancel {
				wantCode, wantStatus = 130, "canceled"
			}
			if code := RunContext(ctx, args, strings.NewReader(""), &stdout, &stderr); code != wantCode || calls.Load() != 1 {
				t.Fatalf("exit %d, want %d, requests %d: %s", code, wantCode, calls.Load(), stderr.String())
			}
			saved, err := os.ReadFile(output)
			if err != nil {
				t.Fatalf("requested result file is missing: %v", err)
			}
			if tc.bundle {
				var reference struct {
					Kind, Status string
					StaticRef    struct{ Sha256 string }
				}
				if err := json.Unmarshal(saved, &reference); err != nil || reference.Kind != "ReviewResultReference" ||
					reference.StaticRef.Sha256 == "" || reference.Status != wantStatus {
					t.Fatalf("bundle result does not reference static warnings: %s (%v)", saved, err)
				}
				bundle, err := engine.OpenBundle(bundleDir, "")
				if err != nil {
					t.Fatal(err)
				}
				stage, err := bundle.StaticStageContext(t.Context())
				if err != nil || stage == nil || len(stage.Report.Findings) != 1 ||
					bundle.Manifest.Entries["static"].Sha256 != reference.StaticRef.Sha256 {
					t.Fatalf("bundle lost its static warning: %v", err)
				}
			} else {
				result := readStaticCombinedTest(t, saved)
				if result.Status != wantStatus || len(result.Static.Findings) != 1 {
					t.Fatalf("combined result lost the outcome or warning: %s", saved)
				}
			}
			pages, err := filepath.Glob(filepath.Join(cwd, "tmp", "*_marinadoreview_report.html"))
			if err != nil || len(pages) != 1 {
				t.Fatalf("expected one HTML report, got %v (%v): %s", pages, err, stderr.String())
			}
			page, err := os.ReadFile(pages[0])
			if err != nil {
				t.Fatal(err)
			}
			_, file, found := strings.Cut(string(page), `<details class="file" id="file-1"`)
			file, _, _ = strings.Cut(file, "</details>")
			_, comments, onLine := strings.Cut(file, "<code>// This is a changed comment that exceeds the configured line length.</code></div>")
			if !found || !onLine || !strings.Contains(comments, "MAX_LINE_LENGTH") {
				t.Fatal("HTML report did not attach the static warning to the changed line")
			}
		})
	}
}

func TestStaticHTMLUnanchoredFindings(t *testing.T) {
	base, head, delta := 60, 61, 1
	stage := engine.StaticStage{Mode: engine.ModeStatic, Decision: engine.AILocalOnly, Report: staticanalysis.Result{
		Status: staticanalysis.Partial, CheckedFiles: 1,
		Findings: []staticanalysis.Finding{{
			Path: "<script>.go", DeclaringType: "Processor", Symbol: "Run", RuleID: staticanalysis.MaxFunctionLines,
			Message: "Long <script> function", Severity: staticanalysis.Warning, Range: staticanalysis.Range{StartLine: 12, StartColumn: 2},
			Base: &base, Head: &head, Delta: &delta, Threshold: &staticanalysis.Threshold{Kind: staticanalysis.UpperBound, Value: 60},
		}, {
			Path: "<script>.go", DeclaringType: "Processor", Symbol: "Run", RuleID: staticanalysis.IdenticalBranches,
			Message: "This branch repeats earlier code", Severity: staticanalysis.Warning,
			Range: staticanalysis.Range{StartLine: 35, StartColumn: 1}, SymbolRange: &staticanalysis.Range{StartLine: 12, StartColumn: 2},
			Related: []staticanalysis.RelatedLocation{{Path: "<related>.go", Range: staticanalysis.Range{StartLine: 32, StartColumn: 3}}},
		}},
		Coverage: []staticanalysis.FileCoverage{{Path: "<script>.go", Status: "limited", Reason: "go_symbol_comparison_limited"}},
	}}
	var out bytes.Buffer
	page := newReviewHTML(review.Snapshot{}, engine.Result{}, engine.RunDetails{}, &stage)
	if err := htmlReportTemplate.Execute(&out, page); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Static analysis", "MAX_FUNCTION_LINES", "Processor.Run", "line 12:2", "60 → 61 (&#43;1)", "&lt;script&gt;.go", "go_symbol_comparison_limited", "line 35:1", "Related <code>&lt;related&gt;.go:32:3</code>"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("report is missing %q", text)
		}
	}
	if strings.Count(out.String(), "Processor.Run") != 1 {
		t.Fatal("findings from the same method appeared in separate groups")
	}
	if strings.Contains(out.String(), "<script>.go") || strings.Contains(out.String(), "<related>.go") || strings.Contains(out.String(), `id="comment-list"`) {
		t.Fatal("local HTML contains unescaped input or an AI results section")
	}
}

func TestStaticHTMLPlacesFindingsInTheFileDiff(t *testing.T) {
	snapshot := review.Snapshot{Files: []review.FileSnapshot{
		{OldPath: "Old.cs", NewPath: "New.cs", Operation: "R", Hunks: []review.Hunk{
			{OldStart: 1, OldCount: 2, NewStart: 1, NewCount: 2, Lines: []string{" class Example", "-old line", "+new line"}},
		}},
		{OldPath: "Other.cs", NewPath: "Other.cs", Operation: "M", SkipReason: "Textual diff unavailable", Hunks: []review.Hunk{
			{OldStart: 2, OldCount: 1, NewStart: 2, NewCount: 1, Lines: []string{"-old", "+hidden"}},
		}},
		{OldPath: "Deleted.cs", NewPath: "Deleted.cs", Operation: "D"},
	}}
	stage := engine.StaticStage{Mode: engine.ModeAll, Report: staticanalysis.Result{
		Status: staticanalysis.Complete, CheckedFiles: 2,
		Findings: []staticanalysis.Finding{
			{Path: "New.cs", RuleID: staticanalysis.MaxFileLines, Range: staticanalysis.Range{StartLine: 1}},
			{Path: "New.cs", RuleID: staticanalysis.DuplicateMethods, Range: staticanalysis.Range{StartLine: 2}},
			{Path: "New.cs", RuleID: staticanalysis.MaxFunctionLines, Range: staticanalysis.Range{StartLine: 40}},
			{Path: "Other.cs", RuleID: staticanalysis.TodoFixme, Range: staticanalysis.Range{StartLine: 2}},
			{Path: "Deleted.cs", RuleID: staticanalysis.TrailingWhitespace, Range: staticanalysis.Range{StartLine: 1}},
		},
	}}
	aiLine := 2
	ai := engine.Result{Kind: "ReviewResult", Status: "complete", Result: review.BatchResult{
		Findings: []review.Finding{{FilePath: "New.cs", NewLine: &aiLine, Severity: 1, Title: "AI comment"}},
	}}
	var out bytes.Buffer
	if err := htmlReportTemplate.Execute(&out, newReviewHTML(snapshot, ai, engine.RunDetails{}, &stage)); err != nil {
		t.Fatal(err)
	}
	page := out.String()
	top, files, ok := strings.Cut(page, `<details class="file" id="file-1"`)
	if !ok {
		t.Fatal("renamed file is missing")
	}
	firstFile, rest, _ := strings.Cut(files, "</details>")
	fileNotes, inline, ok := strings.Cut(firstFile, `<div class="diff"`)
	if !ok {
		t.Fatal("renamed file diff is missing")
	}
	for _, rule := range []string{"MAX_FILE_LINES", "MAX_FUNCTION_LINES", "DUPLICATE_METHODS", "TODO_FIXME", "TRAILING_WHITESPACE"} {
		if strings.Contains(top, rule) || strings.Count(page, rule) != 1 {
			t.Errorf("%s must appear once outside the overview", rule)
		}
	}
	if !strings.Contains(fileNotes, "MAX_FILE_LINES") || !strings.Contains(fileNotes, "MAX_FUNCTION_LINES") || strings.Contains(fileNotes, "DUPLICATE_METHODS") {
		t.Error("file-level and off-diff findings must appear under the renamed file heading")
	}
	_, afterLine, ok := strings.Cut(inline, "<code>new line</code></div>")
	if !ok || !strings.Contains(afterLine, "DUPLICATE_METHODS") || !strings.Contains(afterLine, `id="finding-1"`) {
		t.Error("AI and static comments must follow the matching Head line")
	}
	_, other, _ := strings.Cut(rest, `<details class="file" id="file-2"`)
	otherFile, remaining, _ := strings.Cut(other, "</details>")
	if !strings.Contains(otherFile, "TODO_FIXME") || strings.Contains(firstFile, "TODO_FIXME") {
		t.Error("the other file must show its own finding")
	}
	_, deleted, _ := strings.Cut(remaining, `<details class="file" id="file-3"`)
	deletedFile, afterFiles, _ := strings.Cut(deleted, "</details>")
	if strings.Contains(deletedFile, "TRAILING_WHITESPACE") || !strings.Contains(afterFiles, "TRAILING_WHITESPACE") {
		t.Error("a finding without a matching Head path must remain visible after the diffs")
	}
	if !strings.Contains(top, `aria-label="4 comments"`) || !strings.Contains(top, "Комментарии (1)") {
		t.Error("file navigation must count both kinds of comments, and the AI index must count AI comments")
	}
}
