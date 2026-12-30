package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticRustConditionalAndEmptyBranches(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "branches.rs"), "// Synthetic Rust branches.\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, filepath.Join(repo, "branches.rs"), `fn check(a: bool, n: i32) {
    #[allow(unused_braces)]
    #[cfg(any())]
    // This statement is conditionally compiled.
    if a {} else if a {}
    let choice = match n {
        #[cfg(feature = "demo")]
        0 => { if a {} 7 },
        #[cfg_attr(feature = "demo", cfg(any()))]
        1 => 7,
        2 => 11,
        3 => 11,
        _ => 13,
    };
    if a { { /* Deliberately empty. */ } } else { { ; } }
    match n { 0 => { {} }, 1 => { { ; } }, _ => () };
}

#[cfg(any())]
mod hidden {
    fn check(a: bool) {
        let later = || if a {};
        if a {} else if a {}
        if a { let _ = 11; } else { let _ = 11; }
    }
}

mod narrowed {
    #![cfg(any())]
    fn check(a: bool) { if a {} }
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
	policy := rustMetricsFixturePolicy()
	for _, id := range append(formattingRuleIDs(), structuralRuleIDs()...) {
		settings := policy.Rule(Rust, id)
		settings.Enabled = false
		policy.Rules[Rust][id] = settings
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Partial || result.CheckedFiles != 1 || len(result.Findings) != 3 {
		t.Fatalf("unexpected Rust cfg and empty branch report: %+v (%v)", result, err)
	}
	if finding := result.Findings[0]; finding.RuleID != DuplicateSwitchCases || finding.Range.StartLine != 12 ||
		len(finding.Related) != 1 || finding.Related[0].Range.StartLine != 11 {
		t.Errorf("unconditional match pair missing: %+v", finding)
	}
	for i, column := range []int{10, 49} {
		finding := result.Findings[i+1]
		if finding.RuleID != EmptyConditionalBlock || finding.Range.StartLine != 15 || finding.Range.StartColumn != column || len(finding.Related) != 0 {
			t.Errorf("nested empty branch missing: %+v", finding)
		}
	}
	for _, rule := range result.Coverage[0].Rules {
		switch rule.RuleID {
		case DuplicateConditions, IdenticalBranches, DuplicateSwitchCases, EmptyConditionalBlock:
			if rule.Reason != "rust_conditional_compilation" {
				t.Errorf("conditional compilation limitation missing: %+v", rule)
			}
		case EmptyCatch, NestedTernaryOperator:
			if rule.Status != "not_applicable" {
				t.Errorf("conditional compilation affected an inapplicable rule: %+v", rule)
			}
		}
	}
}

func TestStaticRustConditionalBodiesAndSelectionScope(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "example.rs")
	const earlier = `fn compare(n: i32) -> i32 {
    let _ = match n {
        #[cfg(any())]
        0 => 7,
        1 => 8,
        2 => 9,
        _ => 12,
    };
`
	writeFixtureSource(t, file, earlier+"    match n + 1 { 1 => 15, 2 => 16, _ => 20 }\n}\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, earlier+`    match n + 1 { 1 => 15, 2 => 15, _ => 20 }
}

fn conditional_body(a: bool, n: i32) {
    if a {
        #[cfg(any())]
        work();
    } else {
        #[cfg(any())]
        work();
    }
    match n {
        0 => { #[cfg(any())] work(); },
        1 => { #[cfg(any())] work(); },
        _ => (),
    }
}

fn unconditional_body(a: bool) {
    if a { #[cfg(any())] work(); done(); }
    else { #[cfg(any())] work(); done(); }
}

fn done() {}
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
	result, err := selection.Analyze(t.Context(), DefaultPolicy())
	if err != nil || result.Status != Partial || len(result.Findings) != 2 {
		t.Fatalf("unexpected Rust cfg-scoped report: %s, findings %+v, error %v", result.Status, result.Findings, err)
	}
	if first := result.Findings[0]; first.RuleID != DuplicateSwitchCases || first.Symbol != "compare" ||
		first.Range.StartLine != 9 || len(first.Related) != 1 || first.Related[0].Range.StartLine != 9 {
		t.Errorf("known duplicate in a separate selection missing: %+v", first)
	}
	if second := result.Findings[1]; second.RuleID != IdenticalBranches || second.Symbol != "unconditional_body" ||
		second.Range.StartLine != 29 || len(second.Related) != 1 || second.Related[0].Range.StartLine != 28 {
		t.Errorf("duplicate with unconditional statements missing: %+v", second)
	}
	for _, rule := range result.Coverage[0].Rules {
		if rule.RuleID == EmptyConditionalBlock || rule.RuleID == IdenticalBranches || rule.RuleID == DuplicateSwitchCases {
			if rule.Reason != rustConditionalCompilation {
				t.Errorf("missing scoped configuration limitation: %+v", rule)
			}
		}
	}
}
