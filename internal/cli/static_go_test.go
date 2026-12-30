package cli

import (
	"slices"
	"testing"
)

func TestStaticGoReview(t *testing.T) {
	const before = "package demo\n\nfunc changed(a int) bool {\n\treturn a > 0\n}\n"
	const after = "package demo\n\nfunc changed(a, b int) bool {\n\tif a > 0 && b > 0 {\n\t\tif a == b {\n\t\t\treturn true\n\t\t}\n\t}\n\treturn false\n}\n"
	repo := staticTestRepositoryPair(t, map[string]string{"example.go": before}, map[string]string{"example.go": after})
	cwd := t.TempDir()
	writeStaticTestConfig(t, cwd, `max_file_lines = 4
max_function_lines = 3
max_cyclomatic_complexity = 2
max_nesting_depth = 1
max_parameters = 1
max_boolean_operators = 0
`)
	code, out, stderr := runStaticTestCLI(t, cwd, "review", "--mode", "static", "--repo", repo, "--base", "HEAD^", "--fail-on", "warning")
	if code != 10 || stderr != "" {
		t.Fatalf("Go review: exit %d, stderr %q", code, stderr)
	}
	result := decodeStaticTestResult(t, out)
	want := map[string][2]int{
		"MAX_FILE_LINES": {4, 9}, "MAX_FUNCTION_LINES": {3, 8}, "MAX_CYCLOMATIC_COMPLEXITY": {1, 4},
		"MAX_NESTING_DEPTH": {0, 2}, "MAX_PARAMETERS": {1, 2}, "MAX_BOOLEAN_OPERATORS": {0, 1},
	}
	if result.Status != "complete" || !slices.Contains(result.Static.Analyzers, "go-ast/v1") || len(result.StaticFindings) != len(want) {
		t.Fatalf("unexpected Go review result: %+v", result)
	}
	for _, f := range result.StaticFindings {
		rule := testValue(f.RuleID)
		pair, ok := want[rule]
		if !ok || testValue(f.Location.Path) != "example.go" || testValue(f.Severity) != "warning" ||
			f.Measurement.Base == nil || *f.Measurement.Base != pair[0] || f.Measurement.Head == nil || *f.Measurement.Head != pair[1] ||
			f.Measurement.Delta == nil || *f.Measurement.Delta != pair[1]-pair[0] {
			t.Fatalf("unexpected Go finding for %s: %+v", rule, f)
		}
		wantSymbol := "changed"
		if rule == "MAX_FILE_LINES" {
			wantSymbol = ""
		}
		symbol := ""
		if f.Symbol != nil {
			symbol = testValue(f.Symbol.Name)
		}
		if symbol != wantSymbol {
			t.Fatalf("%s symbol = %q, want %q", rule, symbol, wantSymbol)
		}
		delete(want, rule)
	}
}

func TestStaticGoSyntaxLimitPreservesFormatting(t *testing.T) {
	repo := staticTestRepository(t, map[string]string{"bad.go": "package demo\nfunc f(  \n"})
	code, out, stderr := runStaticTestCLI(t, t.TempDir(), "review", "--mode", "static", "--repo", repo, "--base", "HEAD^")
	if code != 3 || stderr != "" {
		t.Fatalf("Go syntax review: exit %d, stderr %q", code, stderr)
	}
	result := decodeStaticTestResult(t, out)
	if result.Status != "partial" || len(result.StaticFindings) != 1 || testValue(result.StaticFindings[0].RuleID) != "TRAILING_WHITESPACE" {
		t.Fatalf("unexpected Go syntax review result: %+v", result)
	}
}
