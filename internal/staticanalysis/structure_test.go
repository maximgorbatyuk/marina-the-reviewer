package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticStructure(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "structure.go")
	writeFixtureSource(t, file, `package fixture
func inspect(a bool, xs []int) {
	n := 0
	for i := 0; i < 2; i++ { n += i }
	switch n { case 1, 2: n++; default: n-- }
	source().finish()
}
`)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, `package fixture
func inspect(a bool, xs []int) {
	n := 0
	for i := 0; i < 2; i++ {
		for _, x := range xs {
			if a { n += x }
		}
	}
	switch n { case 1, 2: n++; case 3: n += 2; default: n-- }
	source().Field.build(argument().part()).finish()
}
`)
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
		"MAX_COGNITIVE_COMPLEXITY": {2, 7}, "MAX_NESTED_LOOPS": {1, 2}, "MAX_LOCAL_VARIABLES": {2, 3},
		"MAX_SWITCH_CASES": {2, 3}, "MAX_CALL_CHAIN_LENGTH": {2, 3},
	}
	thresholds := "max_cognitive_complexity = 2\nmax_nested_loops = 1\nmax_local_variables = 2\nmax_switch_cases = 2\nmax_call_chain_length = 2\n"
	policy, err := parsePolicy([]byte(thresholds))
	if err != nil {
		t.Fatal(err)
	}
	equal := DefaultPolicy()
	for _, id := range semanticRuleIDs() {
		setting := policy.Rule(Go, id)
		setting.Enabled = false
		policy.Rules[Go][id], equal.Rules[Go][id] = setting, setting
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || len(report.Findings) != len(want) {
		t.Fatalf("unexpected structure report: %s %+v (%v)", report.Status, report.Findings, err)
	}
	for _, finding := range report.Findings {
		metric, ok := want[finding.RuleID]
		if !ok || finding.Base == nil || *finding.Base != metric[0] || finding.Head == nil || *finding.Head != metric[1] || finding.Symbol != "inspect" {
			t.Fatalf("unexpected structure measurement: %+v", finding)
		}
		setting := equal.Rule(Go, finding.RuleID)
		setting.Threshold = metric[1]
		equal.Rules[Go][finding.RuleID] = setting
		delete(want, finding.RuleID)
	}
	quiet, err := selection.Analyze(t.Context(), equal)
	if err != nil || quiet.Status != Complete || len(quiet.Findings) != 0 {
		t.Fatalf("metrics at their limits: %s %+v (%v)", quiet.Status, quiet.Findings, err)
	}
}

func TestStaticGoStructureBoundaries(t *testing.T) {
	source := `package fixture
func nested(a, b, c bool) { if a { if b { if c { return } } } }
func early(a, b, c bool) { if a { return }; if b { return }; if c { return } }
func alternatives(a, b bool) { if a { return } else if b { return } else { return } }
func groups(a, b, c, d, e, f bool) { if a && b && (c || d || e) && f { return } }
func operands(a, b, c, d, e bool) { if (a && b) == (c && d) && e { return } }
func connected(a, b, c bool) { if a && (b && c) { return } }
func loops(a, b, c bool) { for a { for b {} }; for c {} }
func siblings(a, b bool) { if a { for b {} } else { for b {} } }
func variables(a int) (result int) {
	a, b := 1, 2
	var c, d int
	{ c := 3; _ = c }
	for _, item := range []int{1} { _ = item }
	select { case value := <-queue: value, more := 1, 2; _, _ = value, more }
	switch n := any(a).(type) { case int: n, next := 0, 1; _, _ = n, next; default: }
	local := func(p int) { var inner int; _ = inner }
	_, _, _, _ = b, c, d, local
	return
}
func cases(n int) { switch n { case 1: fallthrough; case 2, 3: n++; default: n-- }; select { case <-queue: default: } }
func calls() { source().items[0].build(argument().one().two()).finish(); dispatch(a().b(), c().d().e()) }
`
	parsed, err := parseGoMetrics(t.Context(), &review.SourceSnapshot{Path: "structure.go", Content: source})
	if err != nil || !parsed.complete {
		t.Fatalf("parsed = %+v, error %v", parsed, err)
	}
	want := map[string]map[RuleID]int{
		"nested":       {MaxCognitiveComplexity: 6},
		"early":        {MaxCognitiveComplexity: 3},
		"alternatives": {MaxCognitiveComplexity: 3},
		"groups":       {MaxCognitiveComplexity: 4},
		"operands":     {MaxCognitiveComplexity: 4, MaxBooleanOperators: 3},
		"connected":    {MaxCognitiveComplexity: 2, MaxBooleanOperators: 2},
		"loops":        {MaxCognitiveComplexity: 4, MaxNestedLoops: 2},
		"siblings":     {MaxNestedLoops: 1},
		"variables":    {MaxLocalVariables: 10},
		"func literal": {MaxLocalVariables: 1},
		"cases":        {MaxSwitchCases: 2},
		"calls":        {MaxCallChainLength: 3},
	}
	for _, function := range parsed.functions {
		for rule, value := range want[function.name] {
			if got := function.values[rule]; got != value {
				t.Errorf("%s %s = %d, want %d", function.name, rule, got, value)
			}
		}
		delete(want, function.name)
	}
	if len(want) != 0 {
		t.Fatalf("missing functions: %v", want)
	}
}
