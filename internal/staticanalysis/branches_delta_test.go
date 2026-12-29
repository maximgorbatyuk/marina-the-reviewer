package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticBranchOccurrenceDelta(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const source = `function replaced(n) {
  switch (n) {
    case 1: return 5;
    case 8: return 5;
    default: return 0;
  }
}
function inserted(n) {
  switch (n) {
    case 1: return 5;
    case 2: return 5;
    default: return 0;
  }
}
function prefix(a, b, c, d) {
  if (a) return 0;
  else if (b) return 1;
  else if (b) return 2;
  else if (d) { /* empty */ }
}
function unsure(ok, check) {
  if (check()) return 1;
  else if (check()) return 2;
  if (ok) return 3;
  return 4;
}
function ternary(a, b) {
  return a ? (b ? 5 : 6) : 7;
}
`
	file := filepath.Join(repo, "delta.js")
	writeFixtureSource(t, file, source)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, strings.NewReplacer(
		"case 8:", "case 9:",
		"case 2: return 5;", "case 0: return 5;\n    case 2: return 5;",
		"if (a) return 0;", "if (c) return 0;",
		"if (ok) return 3;", "if (ok) return 3;\n  else if (ok) return 5;",
		"b ? 5 : 6", "b ? 5 : 9",
	).Replace(source))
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
	if err != nil || result.Status != Partial || len(result.Findings) != 3 {
		t.Fatalf("unexpected result: %s, findings %+v, error %v", result.Status, result.Findings, err)
	}
	for i, expected := range []struct {
		symbol        string
		rule          RuleID
		line, related int
	}{
		{"replaced", DuplicateSwitchCases, 4, 3},
		{"inserted", DuplicateSwitchCases, 11, 10},
		{"unsure", DuplicateConditions, 26, 25},
	} {
		issue := result.Findings[i]
		if issue.Symbol != expected.symbol || issue.RuleID != expected.rule || issue.Range.StartLine != expected.line ||
			len(issue.Related) != 1 || issue.Related[0].Range.StartLine != expected.related {
			t.Errorf("finding %d: got %+v, want %+v", i, issue, expected)
		}
	}
}

func TestStaticEmptyConditionalOccurrence(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const source = `package fixture
func run(a bool) {
	if a {
		// Previous blank branch.
	} else { work(1) }
	if a {
		work(2)
	} else { work(3) }
	if a {
		// This existing empty branch stays empty.
	} else { work(4) }
}
`
	file := filepath.Join(repo, "empty.go")
	writeFixtureSource(t, file, source)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, strings.NewReplacer(
		"// Previous blank branch.", "work(0)",
		"work(2)", "// A newly empty branch.",
		"work(4)", "work(5)",
	).Replace(source))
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
	if err != nil || result.Status != Complete || len(result.Findings) != 1 || result.Findings[0].RuleID != EmptyConditionalBlock || result.Findings[0].Range.StartLine != 6 {
		t.Fatalf("unexpected result: %s, findings %+v, error %v", result.Status, result.Findings, err)
	}
}

func TestStaticIndependentBranchGroups(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const source = `package fixture
func ifGroups(a, b bool) {
	if a { run(1) } else if b { run(1) } else { run(80) }
	if a { run(1) } else if b { run(2) } else { run(90) }
}
func switchGroups(n int) {
	switch n { case 0: run(1); case 1: run(1); default: run(80) }
	switch n { case 0: run(1); case 1: run(2); default: run(90) }
}
func conditionGroups(a, b bool) {
	if a { run(1) } else if a { run(4) } else { run(80) }
	if a { run(5) } else if b { run(6) } else { run(90) }
}
`
	file := filepath.Join(repo, "groups.go")
	writeFixtureSource(t, file, source)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, strings.NewReplacer(
		"run(1) } else { run(80)", "run(2) } else { run(80)",
		"run(2) } else { run(90)", "run(1) } else { run(90)",
		"case 1: run(1); default: run(80)", "case 1: run(2); default: run(80)",
		"case 1: run(2); default: run(90)", "case 1: run(1); default: run(90)",
		"else if a { run(4)", "else if b { run(4)",
		"else if b { run(6)", "else if a { run(6)",
	).Replace(source)+`func switchNoOps(n int) {
	switch n {
	case 0: { /* One. */ }
	case 1: { /* Two. */ }
	default: run(12)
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
	result, err := selection.Analyze(t.Context(), DefaultPolicy())
	want := []RuleID{IdenticalBranches, DuplicateSwitchCases, DuplicateConditions}
	if err != nil || result.Status != Complete || len(result.Findings) != len(want) {
		t.Fatalf("unexpected result: %s, findings %+v, error %v", result.Status, result.Findings, err)
	}
	for i, issue := range result.Findings {
		if issue.RuleID != want[i] || issue.Range.StartLine != 4+4*i || len(issue.Related) != 1 || issue.Related[0].Range.StartLine != issue.Range.StartLine {
			t.Errorf("finding %d has wrong rule or group: %+v", i, issue)
		}
	}
}
