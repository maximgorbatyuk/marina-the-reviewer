package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticRustFunctionStructure(t *testing.T) {
	const source = `fn nested(a: bool, b: bool, c: bool) { if a { if b { if c { return; } } } }
fn early(a: bool, b: bool, c: bool) { if a { return; } if b { return; } if c { return; } }
fn alternatives(a: bool, b: bool) { if a {} else if b {} else {} }
fn groups(a: bool, b: bool, c: bool, d: bool, e: bool) {
    if (a && b) == (c && d) && e {}
    if a && (b && c) {}
    sinks(a && b, c && d);
}
fn siblings(a: bool, b: bool) { if a { while b {} } else { while b {} } }
fn nested_loops(a: bool, b: bool) { 'outer: loop { while b { break 'outer; } if a { break; } } }
fn selections(input: i32, guard: bool) {
    match input { 0 | 1 => (), 2 if guard => (), tail @ _ => () }
    match input { 0 => match input { 1 => (), _ => () }, _ => () }
}
fn bindings(input: i32) {
    let (a, [b, _, c]) = values();
    let Parts { x, y: mapped, .. } = parts();
    let mut a = a;
    for (index, _) in rows() { let a = index; }
    if let Some(mut item) = find() { use_value(item); }
    let Some(ref found) = find() else { return; };
    match input { Left(ref handler) | Right(ref handler) => use_value(handler), constants::LIMIT => (), _ => () }
    let nested = |parameter| { let owner = 1; use_value(owner); };
    syntax_inside_macro!(let never = 1; loop { f().g().h(); });
}
fn receiver() {
    (&*select().prepare().await?).field[argument().part()].run::<u8>().finish();
    collect(left().second(), right().second());
}
fn conditional_receiver(flag: bool) { (if flag { make().first() } else { get() }).finish(); }
fn match_receiver(input: i32) { (match input { 0 => make().first().second(), _ => get() }).finish(); }
fn block_receiver() { ({ side_effect().inner().call(); get() }).finish(); }
fn deferred() { let future = async { while flag { run(); } }; }
fn unwrapping() { let Some(ref result) = get() else { if available() { return; } return; }; }
`
	result, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "structure.rs", Content: source}, ".rs")
	if err != nil || !result.complete {
		t.Fatalf("unexpected Rust structure parse: %+v, err=%v", result, err)
	}
	want := map[string]map[RuleID]int{
		"nested":               {MaxCognitiveComplexity: 6},
		"early":                {MaxCognitiveComplexity: 3},
		"alternatives":         {MaxCognitiveComplexity: 3},
		"groups":               {MaxCognitiveComplexity: 8, MaxBooleanOperators: 3},
		"siblings":             {MaxNestedLoops: 1},
		"nested_loops":         {MaxNestedLoops: 2, MaxCognitiveComplexity: 5},
		"selections":           {MaxSwitchCases: 3, MaxCognitiveComplexity: 6},
		"bindings":             {MaxLocalVariables: 12, MaxNestedLoops: 1, MaxCallChainLength: 1},
		"nested closure":       {MaxLocalVariables: 1, MaxNestedLoops: 0},
		"receiver":             {MaxCallChainLength: 4, MaxCognitiveComplexity: 0, MaxCyclomaticComplexity: 2},
		"conditional_receiver": {MaxCallChainLength: 3},
		"match_receiver":       {MaxCallChainLength: 4},
		"block_receiver":       {MaxCallChainLength: 3},
		"deferred":             {MaxCognitiveComplexity: 0, MaxNestedLoops: 0, MaxCallChainLength: 0},
		"future closure":       {MaxCognitiveComplexity: 1, MaxNestedLoops: 1, MaxCallChainLength: 1},
		"unwrapping":           {MaxCognitiveComplexity: 3, MaxLocalVariables: 1},
	}
	count := len(want)
	for _, function := range result.functions {
		key := function.name
		if function.closure {
			key += " closure"
		}
		for rule, value := range want[key] {
			if got, known := function.values[rule]; !known || got != value {
				t.Errorf("%s %s = %d (known %t), want %d", key, rule, got, known, value)
			}
		}
		delete(want, key)
	}
	if len(want) != 0 || len(result.functions) != count {
		t.Errorf("unexpected callables: %+v, missing %v", result.functions, want)
	}
}

func TestStaticRustPinnedStructure(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "structure.rs")
	const baseFunction = `fn measure(a: bool, b: bool, c: bool, input: i32) {
    let old = 1;
    while a { keep(old); }
    match input { 0 | 1 => (), _ => () }
    pick().finish();
}
`
	const headFunction = `fn measure(a: bool, b: bool, c: bool, input: i32) {
    let (old, limit) = values();
    while a {
        for index in 0..limit {
            if b && c { keep(index); }
        }
    }
    match input { 0 | 1 => (), 2 if a => (), _ => () }
    pick().field[argument().take()].step::<u8>()?.serve().await.finish();
}
`
	unchanged := strings.Replace(headFunction, "fn measure", "fn steady", 1)
	writeFixtureSource(t, path, baseFunction+unchanged)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, headFunction+unchanged)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	want := map[RuleID][2]int{
		MaxCognitiveComplexity: {2, 10}, MaxNestedLoops: {1, 2}, MaxLocalVariables: {1, 3},
		MaxSwitchCases: {2, 3}, MaxCallChainLength: {2, 4},
	}
	policy := rustMetricsFixturePolicy()
	for _, id := range duplicateRuleIDs() {
		settings := policy.Rule(Rust, id)
		settings.Enabled = false
		policy.Rules[Rust][id] = settings
	}
	for rule, values := range want {
		policy.Rules[Rust][rule] = RuleSettings{Enabled: true, Severity: Warning, Threshold: values[0]}
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || len(report.Findings) != len(want) {
		t.Fatalf("expected only the five grown Rust metrics, got %s: %+v, err=%v", report.Status, report.Findings, err)
	}
	for _, finding := range report.Findings {
		values, ok := want[finding.RuleID]
		if !ok || finding.Symbol != "measure" || finding.Base == nil || *finding.Base != values[0] || finding.Head == nil || *finding.Head != values[1] {
			t.Fatalf("unexpected Rust finding: %+v", finding)
		}
		policy.Rules[Rust][finding.RuleID] = RuleSettings{Enabled: true, Severity: Warning, Threshold: values[1]}
		delete(want, finding.RuleID)
	}
	report, err = selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || len(report.Findings) != 0 {
		t.Fatalf("equal thresholds must be allowed: %+v, err=%v", report, err)
	}
}

func TestStaticRustRefutableBindingsLimitOneRule(t *testing.T) {
	for _, ambiguousHead := range []bool{false, true} {
		name := "base"
		if ambiguousHead {
			name = "head"
		}
		t.Run(name, func(t *testing.T) {
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			path := filepath.Join(repo, "bindings.rs")
			exact := "let first = 1;"
			ambiguous := "match input { LIMIT => (), Some(candidate) => (), _ => () };"
			baseSource, headSource := ambiguous, exact
			if ambiguousHead {
				baseSource, headSource = exact, ambiguous
			}
			writeFixtureSource(t, path, "fn count(input: Option<i32>) { "+baseSource+" }\n")
			base := commitFixture(t, repo, "base")
			writeFixtureSource(t, path, "fn count(input: Option<i32>) { "+headSource+" let second = 2; }\n")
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
			policy.Rules[Rust][MaxLocalVariables] = RuleSettings{Enabled: true, Severity: Warning, Threshold: 0}
			report, err := selection.Analyze(t.Context(), policy)
			if err != nil || report.Status != Partial || len(report.Findings) != 0 || len(report.Coverage) != 1 {
				t.Fatalf("unresolved bindings aren't a measured increase: %+v, err=%v", report, err)
			}
			limited := 0
			for _, status := range report.Coverage[0].Rules {
				if status.Status == "limited" {
					if status.RuleID != MaxLocalVariables || status.Reason != "rust_pattern_bindings_unresolved" {
						t.Fatalf("unrelated rule was limited: %+v", status)
					}
					limited++
				}
			}
			if limited != 1 {
				t.Fatalf("expected one limited measurement: %+v", report.Coverage)
			}
		})
	}
}
