package staticanalysis

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticWebPinnedDuplicateLiterals(t *testing.T) {
	for _, tc := range []struct {
		language Language
		name     string
		old      string
		new      string
	}{
		{JavaScript, "fixture.mjs", "export default 'stage 🚀';\nimport 'module-name';\n// 'stage 🚀'\n", "export const next = \"stage \\ud83d\\ude80\";\nimport('module-name');\n"},
		{TypeScript, "fixture.mts", "export const old: string = 'stage A';\nexport * from 'module-name';\n// 'stage A'\n", "export const next: string = `stage \\u0041`;\nimport('module-name');\nimport loader = require('module-name');\n"},
	} {
		t.Run(string(tc.language), func(t *testing.T) {
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			existing := filepath.Join(repo, "existing"+filepath.Ext(tc.name))
			writeFixtureSource(t, existing, tc.old)
			base := commitFixture(t, repo, "base")
			writeFixtureSource(t, filepath.Join(repo, tc.name), tc.new)
			head := commitFixture(t, repo, "head")
			writeFixtureSource(t, filepath.Join(repo, tc.name), "throw new Error('uncommitted');\n")
			snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
			if err != nil {
				t.Fatal(err)
			}
			selection, err := Select(t.Context(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			policy := DefaultPolicy()
			policy.MinDuplicateStringLength[tc.language] = 0
			for _, id := range RuleIDs() {
				setting := policy.Rule(tc.language, id)
				setting.Enabled = id == DuplicateStringLiterals
				if setting.Enabled {
					setting.Threshold = 2
				}
				policy.Rules[tc.language][id] = setting
			}
			result, err := selection.Analyze(t.Context(), policy)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != Complete || len(result.Findings) != 1 {
				t.Fatalf("got %s with %d findings, want one", result.Status, len(result.Findings))
			}
			issue := result.Findings[0]
			if issue.RuleID != DuplicateStringLiterals || issue.Path != tc.name || issue.Range.StartLine != 1 ||
				len(issue.Related) != 1 || issue.Related[0].Path != filepath.Base(existing) || issue.Related[0].Range.StartLine != 1 {
				t.Fatalf("unexpected pinned literal evidence at %s:%d", issue.Path, issue.Range.StartLine)
			}
		})
	}
}

func TestStaticWebDuplicateLiteralEvidence(t *testing.T) {
	source := "var require;\nrequire('native-loader');\n" +
		"import(('dynamic-loader'));\n" +
		"function show(require) { return require('stage 🚀'); }\n" +
		"const escaped = \"stage \\u{1F680}\";\n" +
		"const template = `stage \\ud83d\\ude80`;\n" +
		"const empty = '';\n" +
		"const tagResult = show`stage 🚀`;\n" +
		"const interpolation = `stage ${escaped}`;\n" +
		"const other = 'Stage 🚀';\n" +
		"const firstLine = `left\r\nright`;\n" +
		"const secondLine = \"left\\nright\";\n"
	metrics, err := parseJavaScriptMetrics(t.Context(), &review.SourceSnapshot{Content: source}, ".cjs")
	if err != nil || !metrics.complete || metrics.duplicateLiteralReason != "" {
		t.Fatalf("expected complete literal evidence: %s %s %v", metrics.reason, metrics.duplicateLiteralReason, err)
	}
	var raw []string
	for _, literal := range metrics.duplicateLiterals {
		raw = append(raw, source[literal.span.start:literal.span.end])
	}
	want := []string{"'stage 🚀'", "\"stage \\u{1F680}\"", "`stage \\ud83d\\ude80`", "'Stage 🚀'", "`left\r\nright`", "\"left\\nright\""}
	if !slices.Equal(raw, want) {
		t.Fatalf("unexpected literal positions: %v", raw)
	}
	literals := metrics.duplicateLiterals
	if literals[0].value != literals[1].value || literals[0].value != literals[2].value ||
		literals[0].value == literals[3].value || literals[4].value != literals[5].value {
		t.Fatal("unexpected cooked literal identity")
	}
	mutated := "require = userFunction;\nrequire('uncertain loader');\n"
	metrics, err = parseJavaScriptMetrics(t.Context(), &review.SourceSnapshot{Content: mutated}, ".cjs")
	if err != nil || !metrics.complete || len(metrics.duplicateLiterals) != 0 || metrics.duplicateLiteralReason != "web_loader_binding_unproved" {
		t.Fatalf("unexpected evidence for a reassigned loader: %s %s %v", metrics.reason, metrics.duplicateLiteralReason, err)
	}
}

func TestStaticWebDuplicateASI(t *testing.T) {
	source := "function first() { return value }\n" +
		"function second() { return\n value }\n" +
		"function third() { return /* comment */ value }\n"
	metrics, err := parseJavaScriptMetrics(t.Context(), &review.SourceSnapshot{Content: source}, ".js")
	if err != nil || !metrics.complete || len(metrics.functions) != 3 {
		t.Fatalf("expected three callable bodies: %s %v", metrics.reason, err)
	}
	first, second, third := metrics.functions[0], metrics.functions[1], metrics.functions[2]
	if first.duplicateShape == "" || first.duplicateShape == second.duplicateShape || first.duplicateShape != third.duplicateShape {
		t.Fatal("expected CST shape to distinguish an inserted semicolon and ignore comments")
	}
	var statementEnds []bool
	for _, token := range metrics.duplicateTokens {
		if source[token.start:token.end] == "return" {
			statementEnds = append(statementEnds, metrics.duplicateBoundaries[token.start])
		}
	}
	if !slices.Equal(statementEnds, []bool{false, true, false}) {
		t.Fatalf("unexpected return boundaries: %v", statementEnds)
	}
}

func TestStaticWebPinnedDuplicateMethods(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "existing.mjs"), "function original() { return value }\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, filepath.Join(repo, "changed.mjs"), "function copied() { return /* comment */ value }\nfunction changed() { return\n value }\n")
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
	for _, id := range RuleIDs() {
		setting := policy.Rule(JavaScript, id)
		setting.Enabled = id == DuplicateMethods
		policy.Rules[JavaScript][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || len(result.Findings) != 1 {
		t.Fatalf("expected one copied body: %s %d %v", result.Status, len(result.Findings), err)
	}
	issue := result.Findings[0]
	if issue.RuleID != DuplicateMethods || issue.Path != "changed.mjs" || issue.Range.StartLine != 1 ||
		len(issue.Related) != 1 || issue.Related[0].Path != "existing.mjs" || issue.Related[0].Range.StartLine != 1 {
		t.Fatalf("unexpected pinned method evidence at %s:%d", issue.Path, issue.Range.StartLine)
	}
}

func TestStaticWebDuplicateRequireBindings(t *testing.T) {
	tests := []struct {
		name, suffix, source, reason string
		want                         []string
	}{
		{"js commonjs", ".js", "const value = require('load'); module.exports = value;\n", "", nil},
		{"ts commonjs", ".ts", "const value = require('load'); export = value;\n", "", nil},
		{"unknown loader", ".js", "const value = require('unknown');\n", "web_loader_binding_unproved", nil},
		{"shadowed module", ".js", "const module = {}; module.exports = require('unknown');\n", "web_loader_binding_unproved", nil},
		{"root lexical shadow", ".js", "let require = callback; module.exports = require('data');\n", "", []string{"'data'"}},
		{"local shadow", ".ts", "function call(require) { return require('data') }; export = call;\n", "", []string{"'data'"}},
		{"root var parameter", ".js", "var require; module.exports = require('load');\n", "", nil},
		{"mutated root var", ".ts", "var require = callback; export = require('unknown');\n", "web_loader_binding_unproved", nil},
		{"esm export", ".js", "export default require('unknown');\n", "web_loader_binding_unproved", nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			parse := parseJavaScriptMetrics
			if tc.suffix == ".ts" {
				parse = parseTypeScriptMetrics
			}
			metrics, err := parse(t.Context(), &review.SourceSnapshot{Path: "sample" + tc.suffix, Content: tc.source}, tc.suffix)
			if err != nil || !metrics.complete || metrics.duplicateLiteralReason != tc.reason {
				t.Fatalf("unexpected loader coverage: %s %s %v", metrics.reason, metrics.duplicateLiteralReason, err)
			}
			var raw []string
			for _, literal := range metrics.duplicateLiterals {
				raw = append(raw, tc.source[literal.span.start:literal.span.end])
			}
			if !slices.Equal(raw, tc.want) {
				t.Fatalf("unexpected string positions: %v", raw)
			}
		})
	}
}
