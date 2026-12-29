package staticanalysis

import (
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticTextDiff(t *testing.T) {
	long := strings.Repeat("x", 121)
	for _, tc := range []struct {
		name       string
		base, head string
		lines      []string
		rule       RuleID
		line       int
		oldValue   int
		newValue   int
	}{
		{name: "unchanged rename", base: long + " \n", head: long + " \n"},
		{name: "equal length and trailing space", base: "a" + long + " \n", head: "b" + long + " \n", lines: []string{"-a" + long + " ", "+b" + long + " "}},
		{name: "improved above limit", base: long + "b\n", head: long + "\n", lines: []string{"-" + long + "b", "+" + long}},
		{name: "equals limit", base: "short\n", head: long[:120] + "\n", lines: []string{"-short", "+" + long[:120]}},
		{name: "worsened above limit", base: long + "\n", head: long + "z\n", lines: []string{"-" + long, "+" + long + "z"}, rule: MaxLineLength, line: 1, oldValue: 121, newValue: 122},
		{name: "first regression", base: long[:119] + "\n", head: long + "\n", lines: []string{"-" + long[:119], "+" + long}, rule: MaxLineLength, line: 1, oldValue: 119, newValue: 121},
		{name: "every replacement candidate was shorter", base: "short\nlast\n", head: long + "\nsmall\nlast\n", lines: []string{"-short", "+" + long, "+small", " last"}, rule: MaxLineLength, line: 1, oldValue: -1, newValue: 121},
		{name: "every replacement candidate had no trailing whitespace", base: "short\nlast\n", head: "small \nsmall\nlast\n", lines: []string{"-short", "+small ", "+small", " last"}, rule: TrailingWhitespace, line: 1, oldValue: -1, newValue: -1},
		{name: "shifted line", base: long + "\n", head: "short\n" + long + "\n", lines: []string{"+short", " " + long}},
		{name: "same content moves", base: long + "\na\nb\nc\n", head: "a\nb\nc\n" + long + "\n", lines: []string{"-" + long, " a", " b", " c", "+" + long}},
		{name: "unchanged trailing whitespace after newline conversion", base: "x \r\ny\r\n", head: "x \ny\n", lines: []string{"-x \r", "-y\r", "+x ", "+y"}},
		{name: "copy identical line", base: long + "\nlast\n", head: long + "\n" + long + "\nlast\n", lines: []string{" " + long, "+" + long, " last"}, rule: MaxLineLength, line: 2, oldValue: -1, newValue: 121},
		{name: "copy identical trailing whitespace", base: "x \nlast\n", head: "x \nx \nlast\n", lines: []string{" x ", "+x ", " last"}, rule: TrailingWhitespace, line: 2, oldValue: -1, newValue: -1},
		{name: "moved whitespace only line", base: "package test\n \n\n\n// end\n", head: "package test\n\n\n \n// end\n", lines: []string{" package test", "- ", " ", " ", "+ ", " // end"}},
		{name: "copied whitespace only line", base: "package test\n \n// end\n", head: "package test\n \n \n// end\n", lines: []string{" package test", "  ", "+ ", " // end"}, rule: TrailingWhitespace, line: 3, oldValue: -1, newValue: -1},
		{name: "kept missing newline", base: "before", head: "after", lines: []string{"-before", "+after"}},
		{name: "new missing newline", base: "x\n", head: "x", lines: []string{"-x", "+x"}, rule: MissingFinalNewline, line: 1, oldValue: -1, newValue: -1},
		{name: "growing blank run", base: "a\n\n\nb\n", head: "a\n\n\n\nb\n", lines: []string{" a", " ", " ", "+", " b"}, rule: MaxConsecutiveBlankLines, line: 4, oldValue: 2, newValue: 3},
		{name: "only deletion merges two runs", base: "a\n\n\nz\n\n\nb\n", head: "a\n\n\n\n\nb\n", lines: []string{" a", " ", " ", "-z", " ", " ", " b"}, rule: MaxConsecutiveBlankLines, line: 4, oldValue: 2, newValue: 4},
		{name: "existing blank run shifts", base: "a\n\n\n\nb\n", head: "head\na\n\n\n\nb\n", lines: []string{"+head", " a", " ", " ", " ", " b"}},
		{name: "existing blank run with moved anchors", base: "a\n\n\n\nb\nc\nd\n", head: "c\nd\na\n\n\n\nb\n", lines: []string{"+c", "+d", " a", " ", " ", " ", " b", "-c", "-d"}},
		{name: "new blank run next to old anchors", base: "anchor\n\n\n\noldEnd\nstay\n", head: "anchor\n\n\n\nnewEnd\n\n\n\noldEnd\nstay\n", lines: []string{" anchor", " ", " ", " ", "+newEnd", "+", "+", "+", " oldEnd", " stay"}, rule: MaxConsecutiveBlankLines, line: 8, oldValue: -1, newValue: 3},
		{name: "moved blank run with neither blank mapped by git", base: "a\n\n\n\nb\nc\nd\ne\nf\ng\nh\n", head: "c\nd\ne\nf\ng\nh\na\n\n\n\nb\n", lines: []string{"-a", "-", "-", "-", "-b", " c", " d", " e", " f", " g", " h", "+a", "+", "+", "+", "+b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var hunks []review.Hunk
			if len(tc.lines) != 0 {
				hunks = []review.Hunk{textTestHunk(tc.lines)}
			}
			got, complete, err := compareText(t.Context(), &tc.base, tc.head, DefaultPolicy(), Language("go"), hunks)
			if err != nil || !complete {
				t.Fatalf("comparison: complete=%t err=%v", complete, err)
			}
			if tc.rule == "" {
				if len(got) != 0 {
					t.Fatalf("existing violation was reported: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].RuleID != tc.rule || got[0].Range.StartLine != tc.line {
				t.Fatalf("want %s at line %d, found %+v", tc.rule, tc.line, got)
			}
			finding := got[0]
			assertTextMetric(t, finding.Base, tc.oldValue)
			assertTextMetric(t, finding.Head, tc.newValue)
			if tc.oldValue >= 0 && tc.newValue >= 0 {
				assertTextMetric(t, finding.Delta, tc.newValue-tc.oldValue)
			} else {
				assertTextMetric(t, finding.Delta, -1)
			}
		})
	}
}

func TestStaticTextDiffAmbiguousReplacement(t *testing.T) {
	base := "first " + strings.Repeat("x", 125) + "\nlast\n"
	head := "second " + strings.Repeat("x", 120) + "\nthird " + strings.Repeat("x", 120) + "\nlast\n"
	hunk := textTestHunk([]string{"-first " + strings.Repeat("x", 125), "+second " + strings.Repeat("x", 120), "+third " + strings.Repeat("x", 120), " last"})

	got, complete, err := compareText(t.Context(), &base, head, DefaultPolicy(), Language("typescript"), []review.Hunk{hunk})
	if err != nil || complete || len(got) != 0 {
		t.Fatalf("ambiguous lines cannot establish a new violation: got %+v, complete=%t, err=%v", got, complete, err)
	}
}

func TestStaticTextDiffReorderedReplacement(t *testing.T) {
	long := "// long-label " + strings.Repeat("x", 130)
	base := "package sample\n// small-old\n" + long + "\n// anchor\n"
	for _, tc := range []struct {
		name  string
		extra string
	}{{name: "same width"}, {name: "proven growth", extra: "z"}} {
		t.Run(tc.name, func(t *testing.T) {
			moved := long[:len(long)-1] + "y" + tc.extra
			head := "package sample\n" + moved + "\n// small-new\n// anchor\n"
			hunk := textTestHunk([]string{" package sample", "-// small-old", "-" + long, "+" + moved, "+// small-new", " // anchor"})
			got, complete, err := compareText(t.Context(), &base, head, DefaultPolicy(), Language("go"), []review.Hunk{hunk})
			if tc.extra == "" {
				if err != nil || complete || len(got) != 0 {
					t.Fatalf("uncertain growth: got %+v, complete=%t, err=%v", got, complete, err)
				}
				return
			}
			if err != nil || !complete || len(got) != 1 || got[0].RuleID != MaxLineLength || got[0].Range.StartLine != 2 {
				t.Fatalf("proven growth: got %+v, complete=%t, err=%v", got, complete, err)
			}
			assertTextMetric(t, got[0].Base, -1)
			assertTextMetric(t, got[0].Head, len(moved))
			assertTextMetric(t, got[0].Delta, -1)
		})
	}
}

func TestStaticTextDiffCompetingBlankRunAnchors(t *testing.T) {
	base := "a\n\n\n\nb\nc\nd\ne\nf\ng\nh\n"
	for _, tc := range []struct {
		name  string
		extra string
	}{{name: "competing equal runs"}, {name: "definite longer run", extra: "\n"}} {
		t.Run(tc.name, func(t *testing.T) {
			head := "c\nd\ne\nf\ng\nh\na\n\n\n\n" + tc.extra + "middle\n\n\n\nb\n"
			lines := []string{"-a", "-", "-", "-", "-b", " c", " d", " e", " f", " g", " h", "+a", "+", "+", "+"}
			if tc.extra != "" {
				lines = append(lines, "+")
			}
			lines = append(lines, "+middle", "+", "+", "+", "+b")
			got, complete, err := compareText(t.Context(), &base, head, DefaultPolicy(), Language("go"), []review.Hunk{textTestHunk(lines)})
			if err != nil || complete {
				t.Fatalf("competing anchor claims: got %+v, complete=%t, err=%v", got, complete, err)
			}
			if tc.extra == "" {
				if len(got) != 0 {
					t.Fatalf("cannot locate the new run with certainty: got %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].RuleID != MaxConsecutiveBlankLines || got[0].Range.StartLine != 10 {
				t.Fatalf("longer run must still be reported: got %+v", got)
			}
			assertTextMetric(t, got[0].Base, -1)
			assertTextMetric(t, got[0].Head, 4)
			assertTextMetric(t, got[0].Delta, -1)
		})
	}
}

func TestStaticTextDiffDirectBlankRunSplit(t *testing.T) {
	base := "package demo\n// a\n \n\t\n \t\n// b\n"
	for _, tc := range []struct {
		name  string
		extra string
	}{{name: "equal runs with added blanks"}, {name: "one definite longer run", extra: "\n"}} {
		t.Run(tc.name, func(t *testing.T) {
			head := "package demo\n// a\n \n\n\n" + tc.extra + "// extra\n\n\t\n \t\n// b\n"
			lines := []string{" package demo", " // a", "  ", "+", "+"}
			if tc.extra != "" {
				lines = append(lines, "+")
			}
			lines = append(lines, "+// extra", "+", " \t", "  \t", " // b")
			got, complete, err := compareText(t.Context(), &base, head, DefaultPolicy(), Language("go"), []review.Hunk{textTestHunk(lines)})
			if err != nil || complete {
				t.Fatalf("competing direct claims: got %+v, complete=%t, err=%v", got, complete, err)
			}
			if tc.extra == "" {
				if len(got) != 0 {
					t.Fatalf("cannot locate the new run with certainty: got %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].RuleID != MaxConsecutiveBlankLines || got[0].Range.StartLine != 5 {
				t.Fatalf("longer run must still be reported: got %+v", got)
			}
			assertTextMetric(t, got[0].Base, -1)
			assertTextMetric(t, got[0].Head, 4)
			assertTextMetric(t, got[0].Delta, -1)
		})
	}
	t.Run("only separator added", func(t *testing.T) {
		base := "package demo\n// a\n   \n\t  \n \t \n  \t\n\t\t \n\t \t\n// b\n"
		head := "package demo\n// a\n   \n\t  \n \t \n// extra\n  \t\n\t\t \n\t \t\n// b\n"
		hunk := review.Hunk{OldStart: 3, OldCount: 6, NewStart: 3, NewCount: 7, Lines: []string{"    ", " \t  ", "  \t ", "+// extra", "   \t", " \t\t ", " \t \t"}}
		got, complete, err := compareText(t.Context(), &base, head, DefaultPolicy(), Language("go"), []review.Hunk{hunk})
		if err != nil || !complete || len(got) != 0 {
			t.Fatalf("inherited split must stay clear: got %+v, complete=%t, err=%v", got, complete, err)
		}
	})
}

func TestStaticTextDiffWithoutHunkContext(t *testing.T) {
	long := strings.Repeat("x", 121)
	base := "start\n" + long + "\nend\n"
	head := "first\n" + base + long + "\n"
	hunks := []review.Hunk{
		{OldStart: 0, NewStart: 1, NewCount: 1, Lines: []string{"+first"}},
		{OldStart: 3, NewStart: 5, NewCount: 1, Lines: []string{"+" + long}},
	}
	got, complete, err := compareText(t.Context(), &base, head, DefaultPolicy(), Language("java"), hunks)
	if err != nil || !complete || len(got) != 1 || got[0].RuleID != MaxLineLength || got[0].Range.StartLine != 5 {
		t.Fatalf("comparison: %+v, complete=%t, err=%v", got, complete, err)
	}
}

func textTestHunk(lines []string) review.Hunk {
	h := review.Hunk{OldStart: 1, NewStart: 1, Lines: lines}
	for _, line := range lines {
		if line[0] != '+' {
			h.OldCount++
		}
		if line[0] != '-' {
			h.NewCount++
		}
	}
	if h.OldCount == 0 {
		h.OldStart = 0
	}
	if h.NewCount == 0 {
		h.NewStart = 0
	}
	return h
}

func assertTextMetric(t *testing.T, got *int, want int) {
	t.Helper()
	if want < 0 {
		if got != nil {
			t.Fatalf("want missing measurement, got %d", *got)
		}
		return
	}
	if got == nil || *got != want {
		t.Fatalf("want measurement %d, got %v", want, got)
	}
}
