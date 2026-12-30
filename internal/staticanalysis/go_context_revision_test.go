package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestGoSupplementalTypeChanges(t *testing.T) {
	repo := newFixtureRepository(t)
	source := "package sample\nfunc (T) use() { Arg(0) }\n// " + strings.Repeat("long", 64) + "\n"
	writeFixtureSource(t, filepath.Join(repo, "methods.go"), source)
	types := filepath.Join(repo, "types.go")
	writeFixtureSource(t, types, "package sample\ntype T struct{}\nfunc Arg(int) {}\n")
	base := commitFixture(t, repo, fixtureBaseLabel)
	writeFixtureSource(t, types, "package sample\ntype T struct{}\ntype Arg int\n")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{
		Repository: repo, Base: base, Head: commitFixture(t, repo, fixtureHeadLabel), MaxFileBytes: 128,
	})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := goEvidencePolicy(MaxReferencedTypes)
	rule := policy.Rule(Go, MaxReferencedTypes)
	rule.Threshold = 0
	policy.Rules[Go][MaxReferencedTypes] = rule
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Context == nil || len(report.Context.Sources) != 2 {
		t.Fatalf("expected two pinned supplemental sources, context %+v, error %v", report.Context, err)
	}
	if report.Status != Complete || len(report.Findings) != 1 || report.Findings[0].DeclaringType != "T" {
		t.Fatalf("expected T to gain a reference to Arg, got %s and %+v", report.Status, report.Findings)
	}
}

func TestGoSupplementalSourcePairsWithPinnedCopyOrigin(t *testing.T) {
	base := &review.SourceSnapshot{Path: "origin.go", Revision: review.Base, Content: "package sample\n"}
	head := review.SourceSnapshot{Path: base.Path, Revision: review.Head, Content: base.Content}
	original := Selection{
		snapshot: review.Snapshot{Files: []review.FileSnapshot{
			{OldPath: base.Path, NewPath: "copy.go", Operation: "C", Base: base},
		}},
		context: &review.StaticContext{Sources: []review.SourceSnapshot{head}},
	}
	selected := withGoContext(t.Context(), original)
	if len(selected.snapshot.Files) != 2 {
		t.Fatalf("expected pinned copy and supplemental source, got %+v", selected.snapshot.Files)
	}
	context := selected.snapshot.Files[1]
	if context.Operation != "context" || context.Base != base || context.Head == nil || *context.Head != head {
		t.Fatalf("expected both pinned revisions of the origin, got %+v", context)
	}
	if len(original.snapshot.Files) != 1 || len(original.context.Sources) != 1 {
		t.Fatal("building the private Go selection changed the original inputs")
	}
}
