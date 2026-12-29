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
			Message: "Long <script> function", Severity: staticanalysis.Warning, Range: staticanalysis.Range{StartLine: 12},
			Base: &base, Head: &head, Delta: &delta, Threshold: &staticanalysis.Threshold{Kind: staticanalysis.UpperBound, Value: 60},
		}},
		Coverage: []staticanalysis.FileCoverage{{Path: "<script>.go", Status: "limited", Reason: "go_symbol_comparison_limited"}},
	}}
	var out bytes.Buffer
	page := newReviewHTML(review.Snapshot{}, engine.Result{}, engine.RunDetails{}, &stage)
	if err := htmlReportTemplate.Execute(&out, page); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Static analysis", "MAX_FUNCTION_LINES", "Processor.Run", "line 12", "60 → 61 (&#43;1)", "&lt;script&gt;.go", "go_symbol_comparison_limited"} {
		if !strings.Contains(out.String(), text) {
			t.Errorf("report is missing %q", text)
		}
	}
	if strings.Contains(out.String(), "<script>.go") || strings.Contains(out.String(), `id="comment-list"`) {
		t.Fatal("local HTML contains unescaped input or an AI results section")
	}
}
