package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticBranches(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "branches.go")
	writeFixtureSource(t, file, `package fixture
func run(a, b, c bool, n int) {
	if a { work(1)
	} else if b { work(2)
	} else if a { work(3) }
	if c { work(4)
	} else { work(5) }
}
`)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, `package fixture
func run(a, b, c bool, n int) {
	if a { work(1)
	} else if b { work(2)
	} else if b { work(3) }
	if c { /* Explain this branch. */
	} else { work(5) }
	if a { work(6)
	} else { work(6) }
	switch n {
	case 1, 2: work(7)
	case 3: work(7)
	case 4: work("work(7)")
	}
}
`)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	result, err := selected.Analyze(t.Context(), DefaultPolicy())
	want := map[RuleID][2]int{
		"DUPLICATE_CONDITIONS": {5, 4}, "IDENTICAL_BRANCHES": {9, 8},
		"DUPLICATE_SWITCH_CASES": {12, 11}, "EMPTY_CONDITIONAL_BLOCK": {6, 0},
	}
	if err != nil || result.Status != Complete || len(result.Findings) != len(want) {
		t.Fatalf("branch result %s with %d findings, error %v: %+v", result.Status, len(result.Findings), err, result.Findings)
	}
	for _, finding := range result.Findings {
		lines, ok := want[finding.RuleID]
		if !ok || finding.Range.StartLine != lines[0] || finding.Threshold != nil || finding.Path != "branches.go" || finding.Symbol != "run" ||
			finding.SymbolRange == nil || finding.SymbolRange.StartLine != 2 {
			t.Fatalf("unexpected branch finding: %+v", finding)
		}
		if lines[1] == 0 && len(finding.Related) != 0 || lines[1] != 0 && (len(finding.Related) != 1 || finding.Related[0].Path != finding.Path || finding.Related[0].Range.StartLine != lines[1]) {
			t.Fatalf("incorrect related location: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
	for _, rule := range result.Coverage[0].Rules {
		if rule.RuleID == EmptyCatch || rule.RuleID == NestedTernaryOperator {
			if rule.Status != "not_applicable" || rule.Reason != "syntax_not_applicable" {
				t.Fatalf("incorrect Go coverage: %+v", rule)
			}
		}
	}
}

func TestStaticBranchConditionEffects(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "effects.go")
	writeFixtureSource(t, file, "package fixture\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, `package fixture
func calls(next func() bool) {
	if next() { work(1) } else if next() { work(2) }
}
func middle(a bool, mutate func() bool) {
	if a { work(1) } else if mutate() { work(2) } else if a { work(3) }
}
func init(a bool) {
	if a { work(1) } else if a = true; a { work(2) }
}
func shadow(a bool, b bool) {
	if a { work(1) } else if a := b; a { work(2) }
}
func proven(b bool) {
	a := b
	if a { work(1) } else if a { work(2) }
}
func selection(n int) {
	switch n {
	case 0: work(1); fallthrough
	case 1: work(1)
	case 2, 3: work("work(1)")
	}
}
`)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for _, id := range structuralRuleIDs() {
		setting := policy.Rule(Go, id)
		setting.Enabled = false
		policy.Rules[Go][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Partial || len(result.Findings) != 1 || result.Findings[0].RuleID != DuplicateConditions || result.Findings[0].Symbol != "proven" {
		t.Fatalf("unproved condition or switch body reported: %+v (%v)", result, err)
	}
	for _, rule := range result.Coverage[0].Rules {
		if rule.RuleID == DuplicateConditions && (rule.Status != "violation" || rule.Reason != "condition_stability_unproven") {
			t.Fatalf("condition proof gap lost: %+v", rule)
		}
	}
}
