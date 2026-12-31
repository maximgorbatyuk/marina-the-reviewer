package staticanalysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const formerDuplicateTokenBudget = 1 << 19

func TestDuplicateSourcesShareExactUnchangedIndexes(t *testing.T) {
	before := duplicateIndexFixtureMetrics()
	after := before
	after.duplicateTokens = slices.Clone(before.duplicateTokens)
	const files = 1 + formerDuplicateTokenBudget/maxDuplicateTokensPerFile
	var sources [2][]analyzedSource
	for i := range files {
		path := fmt.Sprintf("source%d.go", i)
		sources[review.Base] = append(sources[review.Base], analyzedSource{path: path, language: Go, metrics: before})
		sources[review.Head] = append(sources[review.Head], analyzedSource{
			path: path, predecessor: path, language: Go, metrics: after,
		})
	}
	index := indexDuplicateSources(t.Context(), Go, sources, true)
	if index.incomplete || len(index.files[review.Base]) != files || len(index.files[review.Head]) != files {
		t.Fatalf("unchanged indexes exhausted the token budget: %d Base, %d Head",
			len(index.files[review.Base]), len(index.files[review.Head]))
	}
	for i, base := range index.files[review.Base] {
		head := index.files[review.Head][i]
		if base == head || &base.prefix[0] != &head.prefix[0] || head.source.predecessor != base.source.path {
			t.Fatal("shared indexes should preserve separate revision metadata and a single token backing slice")
		}
	}
}

func TestDuplicateSourcesIndexPastFormerCorpusCutoff(t *testing.T) {
	metrics := duplicateIndexFixtureMetrics()
	const files = 1 + 2*formerDuplicateTokenBudget/maxDuplicateTokensPerFile
	var sources [2][]analyzedSource
	for i := range files {
		path := fmt.Sprintf("source%02d.java", i)
		sources[review.Base] = append(sources[review.Base], analyzedSource{path: path, language: Java, metrics: metrics})
		sources[review.Head] = append(sources[review.Head], analyzedSource{
			path: path, predecessor: path, language: Java, metrics: metrics,
		})
	}
	const contextPath, copyPath = "zz_original.java", "Copy.java"
	contextFile := analyzedSource{
		path: contextPath, predecessor: contextPath, language: Java,
		metrics: readJavaMetrics(t, "class Original { int original() { return 317; } }\n"),
	}
	sources[review.Base] = append(sources[review.Base], contextFile)
	sources[review.Head] = append(sources[review.Head], contextFile, analyzedSource{
		path: copyPath, report: true, language: Java,
		metrics: readJavaMetrics(t, "class Copy { int copy() { return 317; } }\n"),
	})
	results := map[string]structuralFileResult{copyPath: {}}
	typeSources{files: sources}.compareDuplicates(t.Context(), languageAnalysis{
		language: Java, policy: DefaultPolicy(), results: results,
	})
	result := results[copyPath]
	if result.ruleReasons[DuplicateMethods] != "" || len(result.findings) != 1 ||
		result.findings[0].RuleID != DuplicateMethods || len(result.findings[0].Related) != 1 ||
		result.findings[0].Related[0].Path != contextPath {
		t.Fatalf("lost the match after %d context tokens: %+v", files*maxDuplicateTokensPerFile, result)
	}
}

func TestDuplicateSourceLimitsIdentifyTheMissingEvidence(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		metrics      sourceMetrics
		budget       int
	}{
		{"corpus", "duplicate_corpus_index_limit", duplicateIndexFixtureMetrics(), 0},
		{"file", "duplicate_file_token_limit", sourceMetrics{complete: true, duplicateTokenLimited: true}, maxDuplicateIndexBytes},
		{"parse", "syntax_incomplete", sourceMetrics{reason: "syntax_incomplete"}, maxDuplicateIndexBytes},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := analyzedSource{path: "Source.java", language: Java, metrics: test.metrics}
			sources := [2][]analyzedSource{nil, {source}}
			index := newDuplicateSourceIndex(sources, true)
			index.add(t.Context(), review.Head, 0, source, test.budget)
			expected := RuleLimitation{Reason: test.reason, Revision: "head", Path: source.path}
			if !index.incomplete || !slices.Contains(index.codeDetails, expected) {
				t.Fatalf("expected %+v, got %+v", expected, index.codeDetails)
			}
			if index.literalMissing != (test.name == "parse") {
				t.Fatalf("incorrect literal coverage for %s", test.name)
			}
		})
	}
}

func duplicateIndexFixtureMetrics() sourceMetrics {
	metrics := sourceMetrics{
		complete: true, duplicateContent: strings.Repeat("x ", maxDuplicateTokensPerFile),
		duplicateTokens: make([]metricToken, maxDuplicateTokensPerFile),
	}
	for i := range metrics.duplicateTokens {
		metrics.duplicateTokens[i] = metricToken{start: 2 * i, end: 2*i + 1}
	}
	return metrics
}

func TestDuplicateLiteralEvidenceSurvivesTokenBudget(t *testing.T) {
	const path = "literals.go"
	const before = fixturePackage + "func old() { println(\"repeat\", \"repeat\") }\n"
	const after = before + "func copy() { println(\"repeat\") }\n"
	sources := [2][]analyzedSource{
		{duplicateLiteralBudgetSource(t, path, before, false)},
		{duplicateLiteralBudgetSource(t, path, after, true)},
	}
	index := newDuplicateSourceIndex(sources, true)
	index.add(t.Context(), review.Base, 0, sources[review.Base][0], maxDuplicateIndexBytes)
	index.add(t.Context(), review.Head, 0, sources[review.Head][0], 0)
	if !index.incomplete || !index.literalFallback || index.literalMissing {
		t.Fatal("the token allocation should limit code matches while retaining literal evidence")
	}
	findings := duplicateLiteralBudgetFindings(t, path, index.literals)
	if len(findings) != 1 {
		t.Fatalf("want one retained literal finding, got %+v", findings)
	}
	finding := findings[0]
	if finding.Range.StartLine != 3 || len(finding.Related) != 1 || finding.Related[0].Range.StartLine != 2 {
		t.Fatalf("unexpected retained literal locations: %+v", finding)
	}
	if finding.Head == nil || *finding.Head != 3 {
		t.Fatalf("want three Head literals in %+v", finding)
	}
}

func duplicateLiteralBudgetSource(t *testing.T, path, text string, report bool) analyzedSource {
	t.Helper()
	metrics, err := parseGoMetrics(t.Context(), &review.SourceSnapshot{Path: path, Content: text})
	if err != nil || !metrics.complete {
		t.Fatalf("parse fixture: %v", err)
	}
	source := analyzedSource{path: path, language: Go, report: report, metrics: metrics}
	if report {
		source.predecessor = path
	}
	return source
}

func duplicateLiteralBudgetFindings(t *testing.T, path string, files [2][]*duplicateFile) []Finding {
	lineage := pairDuplicateCallables(t.Context(), files, map[string]bool{path: true}, duplicatePowers())
	groups := duplicateStrings(t.Context(), files[review.Base], files[review.Head], 4)
	results := map[string]structuralFileResult{path: {}}
	rule := DefaultPolicy().Rule(Go, DuplicateStringLiterals)
	reportDuplicateGroups(t.Context(), DuplicateStringLiterals, rule, groups, lineage, results)
	return results[path].findings
}
