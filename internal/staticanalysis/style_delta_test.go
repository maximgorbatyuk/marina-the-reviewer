package staticanalysis

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticStyleScopedDelta(t *testing.T) {
	cases := []struct {
		name, path, base, head string
		language               Language
		rule                   RuleID
		wantLines              []int
		wantPartial            bool
	}{
		{
			name: "formatting identical notes in different methods",
			path: "sample.go", language: Go, rule: TodoFixme,
			base: "package sample\nfunc one() {\n\t// TODO: retain this note\n}\nfunc two() {\n\t// TODO: retain this note\n}\n",
			head: "package sample\nfunc one() {\n\t// TODO:  retain this note\n}\nfunc two() {\n\t// TODO:   retain this note\n}\n",
		},
		{
			name: "a new literal in a different method",
			path: "sample.go", language: Go, rule: MagicNumber,
			base:      "package sample\nfunc previous(value int) int {\n\treturn value + 42\n}\nfunc current(input int) int {\n\treturn input\n}\n",
			head:      "package sample\nfunc previous(value int) int {\n\treturn value\n}\nfunc current(input int) int {\n\treturn input + 42\n}\n",
			wantLines: []int{6},
		},
		{
			name: "a new declaration alongside an opaque old macro",
			path: "sample.rs", language: Rust, rule: NamingConvention,
			base:        "fn describe() { println!(\"sample\"); }\n",
			head:        "fn describe() { println!(\"sample\"); }\nfn NameBecomesWrong() {}\n",
			wantLines:   []int{2},
			wantPartial: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := managedSemanticFixture(t, tc.language, tc.path, tc.base, tc.head, func(id RuleID) bool { return id == tc.rule })
			var lines []int
			for _, finding := range result.Findings {
				if finding.RuleID != tc.rule || finding.Path != tc.path {
					t.Fatalf("unexpected finding: %+v", finding)
				}
				lines = append(lines, finding.Range.StartLine)
			}
			if !slices.Equal(lines, tc.wantLines) {
				t.Fatalf("want lines %v, got %+v with coverage %+v", tc.wantLines, result.Findings, result.Coverage)
			}
			if (result.Status == Partial) != tc.wantPartial {
				t.Fatalf("unexpected coverage status %s: %+v", result.Status, result.Coverage)
			}
		})
	}
}

func TestStaticStyleMovedMethod(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	origin := filepath.Join(repo, "origin.go")
	destination := filepath.Join(repo, "destination.go")
	const originBody = "package sample\nfunc original() {}\n"
	const destinationBody = "package sample\nfunc destination() {}\n"
	const movedBody = "func moved(input int) int {\n\t// TODO: retain this note\n\treturn input + 42\n}\n"
	writeFixtureSource(t, origin, originBody+movedBody)
	writeFixtureSource(t, destination, destinationBody)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, origin, originBody)
	writeFixtureSource(t, destination, destinationBody+"func moved(input int) int {\n\t// TODO: retain this note\n\t// FIXME: add one new note\n\treturn input + 42\n}\n")
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head, ExactBase: true})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for _, id := range RuleIDs() {
		setting := policy.Rule(Go, id)
		setting.Enabled = id == TodoFixme || id == MagicNumber
		policy.Rules[Go][id] = setting
	}
	report, err := selected.Analyze(t.Context(), policy)
	if err != nil || len(report.Findings) != 1 {
		t.Fatalf("expected only the new note on the moved method: %+v (%v)", report.Findings, err)
	}
	finding := report.Findings[0]
	if finding.RuleID != TodoFixme || finding.Path != "destination.go" || finding.Range.StartLine != 5 {
		t.Fatalf("unexpected style finding: %+v", finding)
	}
}
