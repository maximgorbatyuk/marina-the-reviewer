package staticanalysis

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestStaticTextPhysicalLines(t *testing.T) {
	policy := DefaultPolicy()
	astral := "🧭"
	const csharp = Language("csharp")
	head := strings.Repeat(astral, 120) + "\r\n" +
		"\t" + strings.Repeat(astral, 119) + " \r\n" +
		" \t\r\n\r\n\r\n" +
		"é"
	got, complete, err := compareText(t.Context(), nil, head, policy, csharp, nil)
	if err != nil || !complete {
		t.Fatalf("comparison: complete=%t err=%v", complete, err)
	}
	want := []struct {
		rule RuleID
		pos  Range
		head int
	}{
		{MaxLineLength, Range{2, 121, 2, 122}, 121},
		{TrailingWhitespace, Range{2, 121, 2, 122}, -1},
		{TrailingWhitespace, Range{3, 1, 3, 3}, -1},
		{MaxConsecutiveBlankLines, Range{5, 1, 5, 1}, 3},
		{MissingFinalNewline, Range{6, 2, 6, 2}, -1},
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d findings: %+v", len(want), got)
	}
	for _, expected := range want {
		checked := false
		for _, finding := range got {
			if finding.RuleID == expected.rule && finding.Range == expected.pos {
				checked = true
				if finding.Base != nil || finding.Delta != nil {
					t.Fatalf("new file has no base measurement: %+v", finding)
				}
				if expected.head >= 0 && (finding.Head == nil || *finding.Head != expected.head || finding.Threshold == nil || finding.Threshold.Kind != UpperBound) {
					t.Fatalf("finding %s lacks its upper-bound measurement: %+v", finding.RuleID, finding)
				}
			}
		}
		if !checked {
			t.Errorf("missing rule %s at %+v: %+v", expected.rule, expected.pos, got)
		}
	}
}

func TestStaticTextFinalNewline(t *testing.T) {
	for _, tc := range []struct {
		name, head string
		missing    bool
	}{
		{"empty", "", false},
		{"LF", "x\n", false},
		{"CRLF", "x\r\n", false},
		{"CR", "x\r", true},
		{"none", "x", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, complete, err := compareText(t.Context(), nil, tc.head, DefaultPolicy(), Language("go"), nil)
			if err != nil || !complete {
				t.Fatalf("comparison: complete=%t err=%v", complete, err)
			}
			found := len(got) == 1 && got[0].RuleID == MissingFinalNewline
			if found != tc.missing || len(got) > 1 {
				t.Fatalf("unexpected result: %+v", got)
			}
		})
	}
}

func TestStaticTextCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err := compareText(ctx, nil, strings.Repeat("x", 1<<20), DefaultPolicy(), Language("go"), nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v, want canceled", err)
	}
}

func TestStaticTextBudgets(t *testing.T) {
	for _, tc := range []struct {
		name, head string
		findings   int
	}{
		{"lines", strings.Repeat("\n", maxTextLines+1), 0},
		{"findings", strings.Repeat("x \n", maxAnalyzerFindingsPerFile+1), maxAnalyzerFindingsPerFile},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, complete, err := compareText(t.Context(), nil, tc.head, DefaultPolicy(), Language("rust"), nil)
			if err != nil || complete || len(got) != tc.findings {
				t.Fatalf("comparison: %d findings, complete=%t, err=%v", len(got), complete, err)
			}
		})
	}
}
