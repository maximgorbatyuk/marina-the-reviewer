package staticanalysis

import (
	"strings"
	"testing"
)

func TestFormattingMoveWithUnscannedSource(t *testing.T) {
	const (
		source = "source.go"
		target = "target.go"
		moved  = "func moved() {} "
		added  = "func added() {} "
	)
	span := textLineRange(1, 1, len(moved))
	before := []analyzedSource{{
		path: source,
		metrics: sourceMetrics{
			duplicateContent: moved + "\n" + strings.Repeat("\n", maxTextLines),
		},
	}}
	after := []analyzedSource{{path: target}}
	matches := []functionMatch{{
		file:       target,
		beforePath: source,
		before:     &functionMetrics{position: span},
		function:   functionMetrics{position: span},
	}}
	results := map[string]structuralFileResult{}
	collectFormattingMoves(t.Context(), before, after, matches, results)

	policy := DefaultPolicy()
	findings, limits, err := compareText(t.Context(), policy, Go, textComparison{
		head:  moved + "\n" + added + "\n",
		moves: results[target].textMoves,
	})
	if err != nil || limits[TrailingWhitespace] != limitedTextComparison {
		t.Fatalf("move without text evidence: findings=%+v limits=%v err=%v", findings, limits, err)
	}
	if len(findings) != 1 || findings[0].RuleID != TrailingWhitespace || findings[0].Range.StartLine != 2 {
		t.Fatalf("expected only the new trailing whitespace outside the move: %+v", findings)
	}
}
