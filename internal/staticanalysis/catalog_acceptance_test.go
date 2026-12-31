package staticanalysis

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticCatalogPolicyAndCoverage(t *testing.T) {
	languages := SupportedLanguages()
	var config strings.Builder
	for _, rule := range ruleDefinitions {
		key := strings.ToLower(string(rule.id))
		if rule.bound != "" {
			fmt.Fprintf(&config, "%s = %d\n", key, rule.defaultValue.Threshold+1)
		}
		fmt.Fprintf(&config, "enabled.%s = false\nseverity.%s = \"critical\"\n", key, key)
	}
	common := loadTestPolicy(t, config.String())
	for i, language := range languages {
		fmt.Fprintf(&config, "\n[languages.%s]\n", language)
		for _, rule := range ruleDefinitions {
			if rule.bound != "" {
				fmt.Fprintf(&config, "%s = %d\n", strings.ToLower(string(rule.id)), rule.defaultValue.Threshold+i+2)
			}
		}
	}
	policy := loadTestPolicy(t, config.String())
	for i, language := range languages {
		for _, rule := range ruleDefinitions {
			want := RuleSettings{Severity: Critical}
			if rule.bound != "" {
				want.Threshold = rule.defaultValue.Threshold + 1
			}
			if got := common.Rule(language, rule.id); got != want {
				t.Errorf("%s/%s common settings = %+v, want %+v", language, rule.id, got, want)
			}
			if rule.bound != "" {
				want.Threshold += i + 1
			}
			if got := policy.Rule(language, rule.id); got != want {
				t.Errorf("%s/%s settings = %+v, want %+v", language, rule.id, got, want)
			}
		}
	}

	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "README"), "synthetic sources\n")
	base := commitFixture(t, repo, "base")
	files := []struct {
		path, content string
		language      Language
	}{
		{"sample.go", "package sample\nfunc review() {}\n", Go},
		{"Sample.java", "class Sample {}\n", Java},
		{"Sample.cs", "class Sample {}\n", CSharp},
		{"sample.rs", "fn review() {}\n", Rust},
		{"sample.ts", "export function review(): void {}\n", TypeScript},
		{"sample.js", "function review() {}\n", JavaScript},
	}
	for _, file := range files {
		writeFixtureSource(t, filepath.Join(repo, file.path), file.content+"// TODO check coverage  ")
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
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || report.CheckedFiles != len(files) || len(report.Findings) != 0 ||
		report.BaseSha != base || report.HeadSha != head || report.PolicySha256 != policy.Hash() {
		t.Fatalf("disabled catalog: status %s, checked %d, findings %d, error %v", report.Status, report.CheckedFiles, len(report.Findings), err)
	}
	for _, file := range files {
		index := slices.IndexFunc(report.Coverage, func(coverage FileCoverage) bool { return coverage.Path == file.path })
		if index < 0 {
			t.Errorf("no coverage for %s", file.path)
			continue
		}
		coverage := report.Coverage[index]
		if coverage.Language != file.language || coverage.Status != "checked" {
			t.Errorf("%s = %s with status %s", file.path, coverage.Language, coverage.Status)
		}
		checks := RulesForLanguage(file.language)
		applicable := 0
		byID := make(map[RuleID]RuleCoverage, len(coverage.Rules))
		for _, rule := range coverage.Rules {
			if _, exists := byID[rule.RuleID]; exists {
				t.Errorf("%s/%s has duplicate coverage", file.language, rule.RuleID)
			}
			byID[rule.RuleID] = rule
		}
		if len(byID) != len(ruleDefinitions) {
			t.Errorf("%s records coverage for %d rules, want %d", file.language, len(byID), len(ruleDefinitions))
		}
		for _, rule := range ruleDefinitions {
			id := rule.id
			want := RuleCoverage{RuleID: id, Status: "disabled"}
			if id == IgnoredError && file.language != Go ||
				(id == EmptyCatch || id == NestedTernaryOperator) && (file.language == Go || file.language == Rust) {
				want.Status, want.Reason = "not_applicable", "syntax_not_applicable"
			} else {
				applicable++
			}
			if got := byID[id]; got.RuleID != want.RuleID || got.Status != want.Status ||
				got.Reason != want.Reason || got.EvidenceLimited || len(got.Limitations) != 0 {
				t.Errorf("%s/%s coverage = %+v, want %+v", file.language, id, got, want)
			}
			if slices.Contains(checks, id) != (want.Status == "disabled") {
				t.Errorf("%s/%s capabilities disagree with applicable coverage", file.language, id)
			}
		}
		if len(checks) != applicable {
			t.Errorf("%s advertises %d checks, want %d", file.language, len(checks), applicable)
		}
	}
}
