package staticanalysis

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticRustPinnedMetrics(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	fixture := filepath.Join(repo, "fixture.rs")
	writeFixtureSource(t, fixture, `struct Example;
impl Example {
    fn check(&self, a: bool, b: bool) -> bool {
        a || b
    }
}
`)
	const original = "const STAYS: bool = true;\n"
	const moved = "fn moved(a: bool, b: bool, c: bool) -> bool { if a { if b { return c; } } false }\n"
	oldPath := filepath.Join(repo, "old.rs")
	writeFixtureSource(t, oldPath, original+moved)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, fixture, `struct Example;
impl Example {
    fn check(&self, a: bool, b: bool, c: bool) -> bool {
        if a && (b || c) {
            while b {
                if c { return true; }
            }
        } else if c {
            return false;
        }
        a
    }
}
`)
	writeFixtureSource(t, oldPath, original)
	writeFixtureSource(t, filepath.Join(repo, "new.rs"), moved)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	want := map[RuleID]struct{ threshold, base, head int }{
		MaxFileLines: {6, 6, 13}, MaxFunctionLines: {3, 3, 10}, MaxParameters: {2, 2, 3},
		MaxCyclomaticComplexity: {2, 2, 7}, MaxNestingDepth: {1, 0, 3}, MaxBooleanOperators: {1, 1, 2},
		MaxBooleanParameters: {1, 2, 3},
	}
	policy := DefaultPolicy()
	for id, values := range want {
		policy.Rules[Rust][id] = RuleSettings{Enabled: true, Severity: Warning, Threshold: values.threshold}
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || len(report.Findings) != len(want) {
		t.Fatalf("expected %d Rust regressions and no finding for the unchanged move, got %s: %+v, err=%v", len(want), report.Status, report.Findings, err)
	}
	for _, finding := range report.Findings {
		values, ok := want[finding.RuleID]
		if !ok || finding.Language != Rust || finding.Path != "fixture.rs" || finding.Base == nil || *finding.Base != values.base || finding.Head == nil || *finding.Head != values.head {
			t.Fatalf("unexpected Rust finding: %+v", finding)
		}
		if finding.RuleID != MaxFileLines && (finding.Symbol != "check" || finding.DeclaringType != "Example" || finding.Range.StartLine != 3 || finding.Range.StartColumn != 5) {
			t.Fatalf("incorrect Rust declaration identity or range: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
}

func TestStaticRustCallablesAndFlow(t *testing.T) {
	const source = `trait Runner<T> {
    fn declared(&self);
    fn provided(&self, flag: bool) { if flag {} }
}
mod nested {
    struct Entry<T>(T);
    impl<T> Entry<T> where T: Copy {
        fn run<'a>(self: Box<Self>, (a, b): (bool, bool), c: bool, value: &'a T) -> Option<i32> {
            // if match && ||
            let note = r#"if match &&
            // literal text ||"#;
            fn local(flag: bool) { if flag { loop { break; } } }
            let logic = |a: bool, b| if a && b { 1 } else { 0 };
            let future = async /* comment */ move { if c { return 1; } 0 };
            'outer: loop { break 'outer; }
            let Some(value) = find() else { return None };
            if let Some(y) = find() && a && b { consume(y); }
            demo!({ if a && b { loop {} } });
            match find()? {
                Some(value) if a && b => Some(value),
                _ if a || c => Some(0),
                _ => None,
            }
        }
    }
    impl<T> Runner<T> for Entry<T> { fn run(&self, flag: bool) {} }
}
macro_rules! demo { ($value:expr) => { fn expanded() { if true {} } }; }
`
	result, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "metrics.rs", Content: source}, ".rs")
	if err != nil || !result.complete || result.codeLines != 27 || len(result.functions) != 6 {
		t.Fatalf("unexpected Rust callable state: %+v, err=%v", result, err)
	}
	type key struct{ owner, name string }
	type metrics struct{ parameters, cyclomatic, nesting, boolean, lines int }
	want := map[key]metrics{
		{"Runner", "provided"}:                     {1, 2, 1, 0, 1},
		{"nested::Entry<T>", "run"}:                {3, 12, 1, 2, 16},
		{"nested::Entry<T>", "local"}:              {1, 3, 2, 0, 1},
		{"nested::Entry<T>", "logic"}:              {2, 3, 1, 1, 1},
		{"nested::Entry<T>", "future"}:             {0, 2, 1, 0, 1},
		{"nested::<Entry<T> as Runner<T>>", "run"}: {1, 1, 0, 0, 1},
	}
	for _, function := range result.functions {
		id := key{function.owner, function.name}
		expected, ok := want[id]
		got := metrics{function.values[MaxParameters], function.values[MaxCyclomaticComplexity], function.values[MaxNestingDepth], function.values[MaxBooleanOperators], function.values[MaxFunctionLines]}
		if !ok || got != expected || function.fingerprint == "" || function.signature == "" {
			t.Fatalf("function %#v: metrics %+v, want %+v, function=%+v", id, got, expected, function)
		}
		if id.owner == "nested::Entry<T>" && id.name == "run" && function.position != (Range{StartLine: 8, StartColumn: 9, EndLine: 24, EndColumn: 10}) {
			t.Errorf("wrong physical range: %+v", function.position)
		}
		if id.name == "local" && (function.parent != "run" || function.closure) ||
			(id.name == "logic" || id.name == "future") && (function.parent != "run" || !function.closure) {
			t.Errorf("wrong nested callable identity: %+v", function)
		}
		delete(want, id)
	}
}

func TestStaticRustBooleanBoundariesAndUnicode(t *testing.T) {
	const prefix = `const ÉTIQUETTE: &str = "🦀";  `
	const function = `fn résumé(a: bool, b: bool, c: bool, d: bool) {
    let values = [a && b, c || d];
    let pair = (a && b, c || d);
    call(a && b, c || d);
    values[(a && b) || c] || d;
    if (a && b) || (c && d) {} else if a || c {}
    match () { _ => (), }
}`
	source := strings.ReplaceAll(prefix+function+"\n", "\n", "\r\n")
	result, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "unicode.rs", Content: source}, ".rs")
	if err != nil || !result.complete || len(result.functions) != 1 || result.codeLines != 8 {
		t.Fatalf("unexpected Rust Unicode metrics: %+v, err=%v", result, err)
	}
	matched := result.functions[0]
	if matched.name != "résumé" || matched.position != (Range{StartLine: 1, StartColumn: utf8.RuneCountInString(prefix) + 1, EndLine: 8, EndColumn: 2}) {
		t.Fatalf("unexpected Unicode range: %+v", matched)
	}
	if got := matched.values; got[MaxBooleanOperators] != 3 || got[MaxCyclomaticComplexity] != 16 || got[MaxNestingDepth] != 1 {
		t.Fatalf("expression boundaries or else-if/wildcard accounting are incorrect: %+v", got)
	}
}

func TestStaticRustPartialCoverage(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "partial.rs")
	writeFixtureSource(t, path, "fn ready() {}\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, "fn ready() { let invalid = ; }  \n")
	head := commitFixture(t, repo, "broken")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	report, err := selection.Analyze(t.Context(), DefaultPolicy())
	if err != nil || report.Status != Partial || len(report.Coverage) != 1 || report.Coverage[0].Reason != "syntax_incomplete" ||
		len(report.Findings) != 1 || report.Findings[0].RuleID != TrailingWhitespace {
		t.Fatalf("Rust parse failure must preserve text checks: %+v, err=%v", report, err)
	}
	tooLarge := &review.SourceSnapshot{Path: "huge.rs", Content: strings.Repeat(" ", maxTreeSourceBytes+1)}
	limited, err := parseRustMetrics(t.Context(), tooLarge, ".rs")
	if err != nil || limited.complete || limited.reason != "structural_source_limit" {
		t.Fatalf("oversized source wasn't limited: %+v, %v", limited, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := parseRustMetrics(ctx, tooLarge, ".rs"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context cancellation, got %v", err)
	}
}

func TestStaticRustIrrefutableMatchBindings(t *testing.T) {
	cases := []struct {
		pattern, remaining string
		complexity         int
	}{
		{"_", "", 2},
		{"tail @ _", "", 2},
		{"tail @ (_)", "", 2},
		{"ref tail", "", 2},
		{"mut tail", "", 2},
		{"ref mut tail", "", 2},
		{"tail @ _ if guard", ", _ => 3", 3},
		{"ref tail if guard", ", _ => 3", 3},
		{"tail @ 7", ", _ => 3", 3},
		{"ref tail @ 7 if guard", ", _ => 3", 4},
		{"LIMIT", ", _ => 3", 3},
	}
	for _, tc := range cases {
		t.Run(tc.pattern, func(t *testing.T) {
			source := fmt.Sprintf("const LIMIT: i32 = 9;\nfn count(input: i32, guard: bool) -> i32 { match input { 0 => 1, %s => 2%s } }\n", tc.pattern, tc.remaining)
			metrics, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "match.rs", Content: source}, ".rs")
			if err != nil || !metrics.complete || len(metrics.functions) != 1 {
				t.Fatalf("unexpected Rust match metrics: %+v, err=%v", metrics, err)
			}
			got := metrics.functions[0].values[MaxCyclomaticComplexity]
			if got != tc.complexity {
				t.Fatalf("cyclomatic complexity = %d, want %d", got, tc.complexity)
			}
		})
	}
}

func TestStaticRustDocumentationLines(t *testing.T) {
	cases := []struct {
		name, source string
		file, fn     int
	}{
		{"outer comment", "/// Public use\nfn probe() {}\n", 1, 1},
		{"inner comment", "//! Public use\nfn probe() {}\n", 1, 1},
		{"outer attribute", "#[doc = \"Public use\"]\nfn probe() {}\n", 1, 1},
		{"inner attribute", "#![doc = \"Public use\"]\nfn probe() {}\n", 1, 1},
		{"local multiline attribute", "fn probe() {\n    #[doc = r#\"Local\n    documentation\"#]\n    struct Local;\n}\n", 3, 3},
		{"attribute shares a code line", "fn probe() {\n    #[doc = \"Local use\"] struct Local;\n}\n", 3, 3},
		{"ordinary attribute", "#[inline]\nfn probe() {}\n", 2, 1},
		{"doc configuration", "#[doc(hidden)]\nfn probe() {}\n", 2, 1},
		{"doc macro", "#[doc = include_str!(\"README.md\")]\nfn probe() {}\n", 2, 1},
		{"tokens in a macro", "fn probe() {\n    emit!(#[doc = \"text\"]);\n}\n", 3, 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metrics, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "docs.rs", Content: tc.source}, ".rs")
			if err != nil || !metrics.complete || len(metrics.functions) != 1 {
				t.Fatalf("unexpected Rust doc metrics: %+v, err=%v", metrics, err)
			}
			functionLines := metrics.functions[0].values[MaxFunctionLines]
			if metrics.codeLines != tc.file || functionLines != tc.fn {
				t.Fatalf("file/function lines = %d/%d, want %d/%d", metrics.codeLines, functionLines, tc.file, tc.fn)
			}
		})
	}
}

func TestStaticRustPinnedEquivalentBindingsAndDocumentation(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "counter.rs")
	const original = `fn count(input: i32, guard: bool) -> i32 {
    struct Local;
    match input { 0 => 1, _ if guard => 2, _ => 3 }
}
`
	writeFixtureSource(t, path, original)
	base := commitFixture(t, repo, "base")
	const edited = `#![doc = "A count fixture."]
#[doc = "Counts an input."]
fn count(input: i32, guard: bool) -> i32 {
    #[doc = "Local helper type."]
    struct Local;
    match input { 0 => 1, tail @ _ if guard => 2, _ => 3 }
}
`
	writeFixtureSource(t, path, edited)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := rustMetricsFixturePolicy()
	for rule, threshold := range map[RuleID]int{MaxCyclomaticComplexity: 2, MaxFunctionLines: 4, MaxFileLines: 4} {
		policy.Rules[Rust][rule] = RuleSettings{Enabled: true, Severity: Warning, Threshold: threshold}
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || len(report.Findings) != 0 {
		t.Fatalf("equivalent Rust match and documentation changes must not grow metrics: %+v, err=%v", report, err)
	}
}
