package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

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
