package staticanalysis

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticGoBranchScopedEvidence(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "scoped.go")
	writeFixtureSource(t, path, "package fixture\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, `package fixture
func named() (ok bool) {
	if ok { return true } else if ok { return false }
	return ok
}
func declared(value bool) bool {
	var ok bool = value
	if ok { return true } else if ok { return false }
	return ok
}
func empty(a bool) {
	if a { { /* Deliberately blank. */ ; } } else { work(1) }
}
func captured(value bool) bool {
	var ok bool = value
	effect := func() bool { ok = !ok; return ok }
	if ok { return true } else if effect() { return false } else if ok { return false }
	return ok
}
func addressed(value bool) bool {
	var ok bool = value
	keep(&ok)
	if ok { return true } else if ok { return false }
	return ok
}
func shadowed(value bool) bool {
	var ok bool = value
	if ok { return true } else if ok := !ok; ok { return false }
	return ok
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
	if err != nil || result.Status != Partial {
		t.Fatalf("branch evidence status %s, error %v", result.Status, err)
	}
	want := map[string]RuleID{"named": DuplicateConditions, "declared": DuplicateConditions, "empty": EmptyConditionalBlock}
	for _, finding := range result.Findings {
		if finding.RuleID != DuplicateConditions && finding.RuleID != EmptyConditionalBlock {
			continue
		}
		if finding.RuleID != want[finding.Symbol] {
			t.Errorf("unexpected finding in %s: %+v", finding.Symbol, finding)
		}
		delete(want, finding.Symbol)
	}
	if len(want) != 0 {
		t.Fatalf("missing proved scoped branch evidence: %v", want)
	}
}

func TestGoBranchCaptureProofBudget(t *testing.T) {
	const prefix = "package fixture\nfunc outer(a bool) { if a { work(1) } else if a { work(2) }; _ = "
	source := prefix + strings.Repeat("func(p bool){ _ = ", 32) + "0" + strings.Repeat(" }", 32) + " }"
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "scope.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	sites, err := goMetricSites(t.Context(), file)
	if err != nil || len(sites) != 33 {
		t.Fatalf("parsed %d functions, error %v", len(sites), err)
	}
	collector := goBranchCollector{ctx: t.Context(), file: files.File(file.Pos()), remaining: 64}
	if evidence := collector.collect(&sites[0]); !evidence.limited || collector.remaining > 0 {
		t.Fatalf("expected the branch budget to limit nested proof, remaining %d", collector.remaining)
	}
}

func TestGoBranchCaseLabelSpan(t *testing.T) {
	const source = `package fixture
func branch(n int) int {
	switch n {
	case 1, 2: return 5
	default: return 5
	}
}
`
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, "case.go", source, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	sites, err := goMetricSites(t.Context(), file)
	if err != nil || len(sites) != 1 {
		t.Fatalf("parsed %d functions, error %v", len(sites), err)
	}
	collector := goBranchCollector{ctx: t.Context(), file: files.File(file.Pos()), remaining: 1024}
	evidence := collector.collect(&sites[0])
	if len(evidence.groups) != 1 || len(evidence.groups[0].arms) != 2 {
		t.Fatalf("expected two arms: %+v", evidence)
	}
	for i, want := range []string{"case 1, 2:", "default:"} {
		arm := evidence.groups[0].arms[i]
		if got := source[arm.condition.start:arm.condition.end]; got != want {
			t.Errorf("case label = %q, want %q", got, want)
		}
	}
}
