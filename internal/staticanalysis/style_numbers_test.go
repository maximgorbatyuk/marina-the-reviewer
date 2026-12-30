package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticConventionsParenthesizedNumbers(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "base.txt"), "Initial revision.\n")
	base := commitFixture(t, repo, "base")
	const expression = "-(/* sign */ (17)) + x - (17)"
	sources := map[string]string{
		"sample.go":   "package sample\nfunc plus(x int) int { return " + expression + " }\n",
		"Sample.java": "class Sample { int plus(int x) { return " + expression + "; } }\n",
		"Sample.cs":   "class Sample { int Plus(int x) { return " + expression + "; } }\n",
		"sample.rs":   "fn plus(x: i32) -> i32 { " + expression + " }\n",
		"sample.mjs":  "export function plus(x) { return " + expression + "; }\n",
		"sample.mts":  "export function plus(x: number) { return " + expression + "; }\n",
	}
	for path, source := range sources {
		writeFixtureSource(t, filepath.Join(repo, path), source)
	}
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := loadTestPolicy(t, "allowed_magic_numbers = [-17, 1]\n")
	for _, language := range SupportedLanguages() {
		for _, id := range RuleIDs() {
			rule := policy.Rule(language, id)
			rule.Enabled = id == MagicNumber
			policy.Rules[language][id] = rule
		}
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || len(result.Findings) != len(sources) {
		t.Fatalf("want one positive candidate per language: %s %+v %v", result.Status, result.Findings, err)
	}
	for _, finding := range result.Findings {
		source := sources[finding.Path]
		if source == "" {
			t.Fatalf("unexpected source path: %+v", finding)
		}
		lines := strings.Split(source, "\n")
		line := lines[len(lines)-2]
		want := strings.LastIndex(line, "17") + 1
		if finding.RuleID != MagicNumber || finding.Range.StartColumn != want {
			t.Fatalf("binary subtraction should retain its positive numeric operand: %+v", finding)
		}
		delete(sources, finding.Path)
	}
}
