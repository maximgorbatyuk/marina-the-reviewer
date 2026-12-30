package staticanalysis

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

type physicalLineFinding struct {
	rule RuleID
	pos  Range
	head int
}

func TestStaticTextPhysicalLines(t *testing.T) {
	const astral = "🧭"
	head := strings.Repeat(astral, 120) + "\r\n" +
		"\t" + strings.Repeat(astral, 119) + " \r\n" +
		" \t\r\n\r\n\r\n" +
		"é"
	got, limits, err := compareText(t.Context(), DefaultPolicy(), CSharp, textComparison{head: head})
	if err != nil || len(limits) != 0 {
		t.Fatalf("physical line comparison: limits=%v err=%v", limits, err)
	}
	want := []physicalLineFinding{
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
		assertPhysicalLineFinding(t, got, expected)
	}
}

func assertPhysicalLineFinding(t *testing.T, findings []Finding, expected physicalLineFinding) {
	t.Helper()
	index := slices.IndexFunc(findings, func(finding Finding) bool {
		return finding.RuleID == expected.rule && finding.Range == expected.pos
	})
	if index < 0 {
		t.Errorf("missing rule %s at %+v: %+v", expected.rule, expected.pos, findings)
		return
	}
	finding := findings[index]
	if finding.Base != nil || finding.Delta != nil {
		t.Fatalf("new file has no base measurement: %+v", finding)
	}
	if expected.head >= 0 {
		assertTextMetric(t, finding.Head, expected.head)
		if finding.Threshold == nil || finding.Threshold.Kind != UpperBound {
			t.Fatalf("finding %s lacks its upper-bound measurement: %+v", finding.RuleID, finding)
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
			got, limits, err := compareText(t.Context(), DefaultPolicy(), Go, textComparison{head: tc.head})
			if err != nil || len(limits) != 0 {
				t.Fatalf("newline comparison: limits=%v err=%v", limits, err)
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
	_, _, err := compareText(ctx, DefaultPolicy(), Go, textComparison{head: strings.Repeat("x", 1<<20)})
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
			got, limits, err := compareText(t.Context(), DefaultPolicy(), Rust, textComparison{head: tc.head})
			if err != nil || len(limits) == 0 || len(got) != tc.findings {
				t.Fatalf("comparison: %d findings, limits=%v, err=%v", len(got), limits, err)
			}
		})
	}
}

func TestFinalNewlineBeyondLineBudget(t *testing.T) {
	head := strings.Repeat("\n", maxTextLines+1)
	old := "no newline"
	for _, tc := range []struct {
		name   string
		base   *string
		suffix string
		count  int
	}{
		{"terminated", nil, "", 0},
		{"preexisting", &old, "no change", 0},
		{"new missing newline", nil, "конец", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, limits, err := compareText(t.Context(), DefaultPolicy(), Go, textComparison{
				base: tc.base, head: head + tc.suffix,
			})
			if err != nil || limits[MissingFinalNewline] != "" || len(got) != tc.count {
				t.Fatalf("newline: findings=%v limits=%v err=%v", got, limits, err)
			}
			if len(got) == 1 && got[0].Range != textLineRange(maxTextLines+2, 6, 6) {
				t.Fatalf("bad final position: %+v", got)
			}
		})
	}
}
