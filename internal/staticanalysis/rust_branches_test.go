package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticRustBranches(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "branches.rs")
	const old = `fn check(a: bool, b: bool, café: bool, n: i32) {
    if a { visit(1); }
    else if b { visit(2); }
    else if a { visit(3); }
    if café { visit(4); }
    else { visit(5); }
    if b { visit(6); }
    else { visit(6); }
}
`
	writeFixtureSource(t, file, old)
	base := commitFixture(t, repo, "base")
	const current = `fn check(a: bool, b: bool, café: bool, n: i32) {
    if a { visit(1); }
    else if b { visit(2); }
    else if b { visit(3); }
    if café { /* Explain this branch. */ }
    else { visit(5); }
    if b { visit(6); }
    else { /* keep */ visit(6); }
    if a { visit(7); }
    else { visit(7); }
    match n {
        1 | 2 => visit(8),
        3 => visit(8),
        4 => visit("visit(8)"),
        5 => visit(9),
        _ => (),
    }
    let local = true;
    if local && café {}
    else if b { visit(10); }
    else if local && café { visit(11); }
}
`
	writeFixtureSource(t, file, current)
	writeFixtureSource(t, filepath.Join(repo, "uncertain.rs"), `fn uncertain(flag: bool, boxed: Box<bool>) {
    if next() { visit(1); }
    else if next() { visit(2); }
    if flag { visit(3); }
    else if next() { visit(4); }
    else if flag { visit(5); }
    if *boxed { visit(6); }
    else if *boxed { visit(7); }
    if let Some(value) = read() { visit(value); }
    else if let Some(value) = read() { visit(8); }
    if flag { visit(9); }
    let deferred = |state: bool| if state {} else { visit(10); };
    macro_code!({ if flag {} });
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
	for id, settings := range policy.Rules[Rust] {
		if id != DuplicateConditions && id != IdenticalBranches && id != DuplicateSwitchCases && id != EmptyConditionalBlock &&
			id != EmptyCatch && id != NestedTernaryOperator {
			settings.Enabled = false
			policy.Rules[Rust][id] = settings
		}
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Partial || report.CheckedFiles != 2 {
		t.Fatalf("unexpected Rust branches report status: %s, %d files, err=%v", report.Status, report.CheckedFiles, err)
	}
	type location struct {
		path                          string
		line, column, related, relCol int
	}
	want := map[location]RuleID{
		{"branches.rs", 4, 13, 3, 13}:   DuplicateConditions,
		{"branches.rs", 5, 13, 0, 0}:    EmptyConditionalBlock,
		{"branches.rs", 10, 10, 9, 10}:  IdenticalBranches,
		{"branches.rs", 13, 14, 12, 18}: DuplicateSwitchCases,
		{"branches.rs", 19, 22, 0, 0}:   EmptyConditionalBlock,
		{"branches.rs", 21, 13, 19, 8}:  DuplicateConditions,
		{"uncertain.rs", 12, 43, 0, 0}:  EmptyConditionalBlock,
	}
	for _, finding := range report.Findings {
		at := location{path: finding.Path, line: finding.Range.StartLine, column: finding.Range.StartColumn}
		if len(finding.Related) != 0 {
			if len(finding.Related) != 1 || finding.Related[0].Path != finding.Path {
				t.Fatalf("unexpected related locations: %+v", finding)
			}
			at.related, at.relCol = finding.Related[0].Range.StartLine, finding.Related[0].Range.StartColumn
		}
		if want[at] != finding.RuleID || finding.SymbolRange == nil ||
			(finding.Path == "branches.rs" && finding.Symbol != "check") ||
			(finding.Path == "uncertain.rs" && finding.Symbol != "deferred") {
			t.Fatalf("unexpected Rust branch finding at %+v: %+v", at, finding)
		}
		delete(want, at)
	}
	if len(want) != 0 {
		t.Errorf("missing Rust branch findings: %+v", want)
	}
	for _, file := range report.Coverage {
		for _, rule := range file.Rules {
			switch rule.RuleID {
			case EmptyCatch, NestedTernaryOperator:
				if rule.Status != "not_applicable" || rule.Reason != "syntax_not_applicable" {
					t.Errorf("unexpected Rust coverage for %+v", rule)
				}
			case DuplicateConditions:
				if file.Path == "uncertain.rs" && (rule.Status != "limited" || rule.Reason != "condition_stability_unproven") {
					t.Errorf("unknown Rust purity was not accounted for: %+v", rule)
				}
			}
		}
	}
}

func TestRustInitializerBranches(t *testing.T) {
	const source = `const A: () = { if true {} };
static B: () = { if false {} };
fn work() -> () { const { if true {} } }
`
	result := pinnedStructuralResult(t, nil, map[string]string{"sample.rs": source}, DefaultPolicy())
	assertOutsideBranches(t, result, map[RuleID]int{EmptyConditionalBlock: 3})
}
