package staticanalysis

import (
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticPublicationGroupsOnlyConfirmedCauses(t *testing.T) {
	anchor := Range{StartLine: 2, StartColumn: 3, EndLine: 2, EndColumn: 9}
	narrow := Range{StartLine: 2, StartColumn: 4, EndLine: 2, EndColumn: 7}
	other := Range{StartLine: 2, StartColumn: 12, EndLine: 2, EndColumn: 19}
	untouched := Range{StartLine: 1, StartColumn: 4, EndLine: 1, EndColumn: 7}
	selection := Selection{}
	files := []review.FileSnapshot{}
	for _, path := range []string{"left.go", "right.go", "same.java"} {
		files = append(files, review.FileSnapshot{NewPath: path, ChangedLines: []review.ChangedLine{
			{Revision: review.Base, Line: 1}, {Revision: review.Head, Line: 2},
		}})
	}
	for i := range files {
		selection.files = append(selection.files, selectedFile{file: &files[i]})
	}
	allow := &Publication{InlineEligible: true}
	candidates := []Finding{
		{RuleID: DuplicateMethods, Language: Go, Path: "left.go", Range: anchor, Publication: allow, publicationCause: "confirmed extractor"},
		{RuleID: DuplicateCodeBlocks, Language: Go, Path: "right.go", Range: narrow, Publication: allow, publicationCause: "confirmed extractor"},
		{RuleID: DuplicateCodeBlocks, Language: Go, Path: "left.go", Range: untouched, Publication: allow, publicationCause: "confirmed extractor"},
		{RuleID: DuplicateMethods, Language: Java, Path: "same.java", Range: narrow, Publication: allow, publicationCause: "confirmed extractor"},
		{RuleID: SelfAssignment, Language: Go, Path: "right.go", Range: other},
		{RuleID: DuplicateStringLiterals, Language: Go, Path: "right.go", Range: other, Publication: &Publication{SuppressionReason: "moved_only"}},
		{RuleID: DuplicateStringLiterals, Language: Go, Path: "right.go", Range: other},
		{RuleID: UnusedVariable, Language: Go, Path: "right.go", Range: Range{StartLine: 2}},
	}
	run := func(input []Finding) []Finding {
		t.Helper()
		report := slices.Clone(input)
		if err := selection.finalizePublication(t.Context(), report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	report := run(candidates)
	expected := []Publication{
		{SuppressionReason: "duplicate_cause"}, {InlineEligible: true}, {SuppressionReason: "unchanged_target"},
		{InlineEligible: true}, {InlineEligible: true}, {SuppressionReason: "moved_only"},
		{SuppressionReason: "unverified_evidence"}, {SuppressionReason: "unverified_evidence"},
	}
	for i, want := range expected {
		if decision := report[i].Publication; decision == nil || *decision != want {
			t.Errorf("candidate %d decision %+v, want %+v", i, decision, want)
		}
	}
	if related := report[1].Related; !slices.Equal(related, []RelatedLocation{{"left.go", anchor}}) {
		t.Fatalf("representative did not retain the verified companion range: %+v", related)
	}
	if report[4].Message == "" {
		t.Fatal("localized recommendation was not set")
	}
	slices.Reverse(candidates)
	slices.Reverse(selection.files)
	reordered := run(candidates)
	slices.Reverse(reordered)
	if !reflect.DeepEqual(report, reordered) {
		t.Fatalf("publication depends on input order: %+v vs %+v", report, reordered)
	}
}

func TestStaticPublicationLocalizesVerifiedFindingsAcrossLanguages(t *testing.T) {
	report := pinnedStructuralResult(t, nil, map[string]string{
		"simple.go":    "package example\nfunc f() { n := 1; n = n; _ = n }\n",
		"Example.java": "class Example { boolean f(boolean flag) { return flag == true; } }\n",
	}, DefaultPolicy())
	want := map[RuleID]string{SelfAssignment: "записывает то же значение", RedundantBooleanComparison: "логическим литералом"}
	for _, finding := range report.Findings {
		message, exists := want[finding.RuleID]
		if !exists {
			continue
		}
		if finding.Publication == nil || !finding.Publication.InlineEligible || !strings.Contains(finding.Message, message) {
			t.Errorf("expected a localized recommendation at the changed expression: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
	if len(want) != 0 {
		t.Fatalf("expected verified findings for %+v", want)
	}
}

func TestStaticPublicationStableAcrossFileOrderAndParallelism(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	fixtureGit(t, repo, "commit", "--allow-empty", "-qm", "base")
	base := fixtureGit(t, repo, "rev-parse", "HEAD")
	sources := map[string]string{
		"logic.go":     "package example\n// " + strings.Repeat("x", 128) + "\nfunc f() { n := 1; n = n; _ = n }\n",
		"Example.java": "class Example { boolean f(boolean flag) { return flag == true; } }\n",
		"helpers.test.js": "jest.mock('first-module', () => new Proxy({}, { get: (target, key) => target[key] ?? (() => null) }));\n" +
			"jest.mock('second-module', () => new Proxy({}, { get: (target, key) => target[key] ?? (() => null) }));\n",
	}
	for path, source := range sources {
		writeFixtureSource(t, filepath.Join(repo, path), source)
	}
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	initialParallelism := runtime.GOMAXPROCS(1)
	t.Cleanup(func() { runtime.GOMAXPROCS(initialParallelism) })
	analyze := func(reversed bool) Result {
		t.Helper()
		selection, err := Select(t.Context(), snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if reversed {
			// Change discovery order after the pinned manifest has been validated.
			selection.snapshot.Files = slices.Clone(selection.snapshot.Files)
			slices.Reverse(selection.snapshot.Files)
			slices.Reverse(selection.files)
		}
		result, err := selection.Analyze(t.Context(), DefaultPolicy())
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := analyze(false)
	runtime.GOMAXPROCS(4)
	after := analyze(true)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("reordering files and increasing parallelism changed the report: before %+v, after %+v", before.Findings, after.Findings)
	}
	var eligible, diagnostics bool
	for _, finding := range after.Findings {
		if finding.Publication == nil {
			t.Fatalf("finding lacks a publication decision: %+v", finding)
		}
		eligible = eligible || finding.Publication.InlineEligible
		diagnostics = diagnostics || !finding.Publication.InlineEligible
	}
	if !eligible || !diagnostics {
		t.Fatalf("expected recommendations and diagnostics: %+v", after.Findings)
	}
}
