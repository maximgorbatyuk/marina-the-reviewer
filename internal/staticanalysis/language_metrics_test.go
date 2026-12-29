package staticanalysis

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticLanguageMatrix(t *testing.T) {
	want := []RuleID{MaxLineLength, TrailingWhitespace, MaxConsecutiveBlankLines, MissingFinalNewline,
		MaxFileLines, MaxFunctionLines, MaxCyclomaticComplexity, MaxNestingDepth, MaxParameters, MaxBooleanOperators,
		MaxMethodsPerType, MaxFieldsPerType, MaxDependenciesPerType, MaxReferencedTypes, MaxBooleanParameters}
	for _, language := range SupportedLanguages() {
		t.Run(string(language), func(t *testing.T) {
			checks := RulesForLanguage(language)
			for _, id := range want {
				if !slices.Contains(checks, id) {
					t.Errorf("missing check %s", id)
				}
			}
		})
	}
}

func TestStaticMixedRepository(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "README"), "synthetic source\n")
	base := commitFixture(t, repo, "base")
	files := map[string]string{
		"main.go":    "package fixture\nfunc Ready(a, b bool) bool {\n    if a && b { return true }\n    return false\n}\n",
		"Test.java":  "class Test {\n    boolean ready(boolean a, boolean b) {\n        if (a && b) return true;\n        return false;\n    }\n}\n",
		"Test.cs":    "class Test {\n    bool Ready(bool a, bool b) {\n        if (a && b) return true;\n        return false;\n    }\n}\n",
		"logic.rs":   "fn ready(a: bool, b: bool) -> bool {\n    if a && b { return true; }\n    false\n}\n",
		"logic.ts":   "function ready(a: boolean, b: boolean): boolean {\n    if (a && b) return true;\n    return false;\n}\n",
		"logic.js":   "/**\n * @param {boolean} a\n * @param {boolean} b\n */\nfunction ready(a, b) {\n    if (a && b) return true;\n    return false;\n}\n",
		"broken.ts":  "function bad( {\n",
		"unknown.py": "def not_checked(a, b): return a and b\n",
	}
	for path, source := range files {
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
	policy, exact := DefaultPolicy(), DefaultPolicy()
	fileLines := map[Language]int{Go: 5, Java: 6, CSharp: 6, Rust: 4, TypeScript: 4, JavaScript: 4}
	measurements := map[Language]map[RuleID]int{}
	for language, lines := range fileLines {
		want := map[RuleID]int{MaxFileLines: lines, MaxFunctionLines: 4, MaxCyclomaticComplexity: 3,
			MaxNestingDepth: 1, MaxParameters: 2, MaxBooleanOperators: 1, MaxBooleanParameters: 2}
		measurements[language] = want
		for id, measured := range want {
			setting := policy.Rule(language, id)
			setting.Threshold = measured
			exact.Rules[language][id] = setting
			setting.Threshold--
			policy.Rules[language][id] = setting
		}
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Partial || report.CheckedFiles != 7 || len(report.Findings) != 42 {
		t.Fatalf("mixed result status %s, files %d, findings %v, error %v", report.Status, report.CheckedFiles, report.Findings, err)
	}
	for _, finding := range report.Findings {
		want, ok := measurements[finding.Language][finding.RuleID]
		if !ok || finding.Head == nil || *finding.Head != want || finding.Base != nil {
			t.Fatalf("unexpected metric: %+v", finding)
		}
		delete(measurements[finding.Language], finding.RuleID)
	}
	without, err := selection.Analyze(t.Context(), exact)
	if err != nil || without.Status != Partial || len(without.Findings) != 0 {
		t.Fatalf("inclusive thresholds got %s, findings %v, error %v", without.Status, without.Findings, err)
	}
	for _, file := range report.Coverage {
		if file.Path == "broken.ts" && (file.Status != "limited" || len(file.Rules) != len(RulesForLanguage(TypeScript))+1 || file.Rules[0].Status != "passed") {
			t.Fatalf("syntax error suppressed available checks: %+v", file)
		}
		if file.Path == "unknown.py" && (file.Reason != "unsupported_language" || len(file.Rules) != 0) {
			t.Fatalf("unknown language reached the analyzer: %+v", file)
		}
	}
}
