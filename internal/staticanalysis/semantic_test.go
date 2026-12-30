package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticSemanticEvidence(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "flow.go")
	writeFixtureSource(t, file, "package fixture\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, `package fixture

import (
	f "fmt"
	_ "net/http/pprof"
)

func review(flag bool) int {
	unused := 1
	value := 1
	value = value
	if flag == true {
		return value
	} else {
		value++
	}
	return value
	value++
}

func safe(flag bool) int {
	n := 1
	update := func() { n++ }
	update()
	if flag {
		n++
	} else {
		n--
	}
	return n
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
	if err != nil {
		t.Fatal(err)
	}
	want := map[RuleID]int{
		"UNUSED_IMPORT": 4, "UNUSED_VARIABLE": 9, "SELF_ASSIGNMENT": 11,
		"REDUNDANT_BOOLEAN_COMPARISON": 12, "UNNECESSARY_ELSE": 14, "UNREACHABLE_CODE": 18,
	}
	for _, finding := range result.Findings {
		if line, expected := want[finding.RuleID]; expected {
			if finding.Range.StartLine != line || finding.Message == "" || finding.Path != "flow.go" {
				t.Errorf("bad semantic finding: %+v", finding)
			}
			delete(want, finding.RuleID)
		}
		if finding.Symbol == "safe" {
			t.Errorf("safe control produced a finding: %+v", finding)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing semantic findings: %v", want)
	}
}

func TestStaticGoShadowedErrorBinding(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "type.go"), "package fixture\ntype error int\n")
	calls := filepath.Join(repo, "calls.go")
	const source = "package fixture\nfunc status() error { return 0 }\n"
	writeFixtureSource(t, calls, source)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, calls, source+"func update() { status() }\n")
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
	if err != nil || result.Status != Complete || len(result.Findings) != 0 {
		t.Fatalf("shadowed package type has incorrect error evidence: %+v (%v)", result, err)
	}
}

func TestStaticGoSemanticPackageAndAssignmentOrder(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "package.go"), "package fixture\nfunc panic(any) {}\nvar true = false\n")
	file := filepath.Join(repo, "test.go")
	writeFixtureSource(t, file, "package fixture\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, `package fixture
func predicate(in bool) bool { return in == true }
func choose(in bool) int {
	if in { panic(1) } else { return 1 }
	panic(2)
	return 3
}
func keepOriginal(x int) int {
	x, x = 9, x
	return x
}
func localProof(x bool) int {
	if x { return 1 } else { return 2 }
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
	if err != nil || len(result.Findings) != 1 || result.Findings[0].RuleID != UnnecessaryElse || result.Findings[0].Symbol != "localProof" {
		t.Fatalf("shadowed predeclared names or ordered writes changed proof: %+v (%v)", result.Findings, err)
	}
}

func TestGoLocalConstantsAndUnusedVariables(t *testing.T) {
	for _, tc := range []struct{ name, initializer string }{
		{"constant", "const x = 1"},
		{"iota", "const (x = iota; y)"},
		{"variable", "var x = 1"},
		{"short declaration", "x := 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := "package sample\nfunc f() int { " + tc.initializer + "; return x }\n"
			result := pinnedStructuralResult(t, nil, map[string]string{"sample.go": code}, DefaultPolicy())
			if result.Status != Complete || len(result.Findings) != 0 {
				t.Fatalf("status %s, findings %+v", result.Status, result.Findings)
			}
			head := "package sample\nfunc f() int { " + tc.initializer + "; var unused int; return x }\n"
			result = pinnedStructuralResult(t, map[string]string{"sample.go": code}, map[string]string{"sample.go": head}, DefaultPolicy())
			if result.Status != Complete || len(result.Findings) != 1 || result.Findings[0].RuleID != UnusedVariable {
				t.Fatalf("status %s, findings %+v, coverage %+v", result.Status, result.Findings, result.Coverage)
			}
		})
	}
}
