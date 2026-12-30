package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticCSharpCognitiveStructure(t *testing.T) {
	const src = `class Sample {
    void Nested(bool a, bool b, bool c) { if (a) { if (b) { if (c) Use(); } } }
    void Early(bool a, bool b, bool c) { if (!a) return; if (!b) return; if (!c) return; Use(); }
    void Alternatives(bool a, bool b) { if (a) Use(); else if (b) Use(); else Use(); }
    int Recover(bool a) { try { return a ? 1 : 2; } catch (Exception e) { return 3; } }
    int FilteredRecovery(bool a) { try { return 1; } catch (Exception e) when (a) { return a ? 1 : 2; } }
    bool Logical(bool a, bool b, bool c, bool d) => a && (b || c) && d;
    bool Grouped(bool a, bool b, bool c) => a && (b && c);
    bool Comparison(bool a, bool b, bool c, bool d) => (a && b) == (c && d);
    void ComparisonTail(bool a, bool b, bool c, bool d, bool e) { if ((a && b) == (c && d) && e) Use(); }
    void ConnectedTail(bool a, bool b, bool c, bool d, bool e) { if ((a && b) && (c && d) && e) Use(); }
    bool Arguments(bool a, bool b, bool c, bool d) => Both(a && b, c || d);
    void Local(bool a) { void NestedCallable(bool x, bool y) { if (x && y) Use(); } if (a) Use(); }
    int Guard(int value) => value switch { int x when x > 0 => x, _ => 0 };
}`
	result := readCSharpMetrics(t, "cognitive.cs", ".cs", src)
	want := map[string]int{"Nested": 6, "Early": 3, "Alternatives": 3, "Recover": 2, "FilteredRecovery": 5, "Logical": 3,
		"Grouped": 1, "Comparison": 2, "ComparisonTail": 4, "ConnectedTail": 2,
		"Arguments": 2, "Local": 1, "NestedCallable": 2, "Guard": 3}
	for _, fn := range result.functions {
		if expected, exists := want[fn.name]; exists {
			got, known := fn.values[MaxCognitiveComplexity]
			if !known || got != expected {
				t.Errorf("%s cognitive complexity = %d (measured %v), want %d", fn.name, got, known, expected)
			}
			if fn.name == "Comparison" && fn.values[MaxBooleanOperators] != 2 {
				t.Errorf("comparison changed the existing Boolean operand metric: %+v", fn.values)
			}
			if fn.name == "ComparisonTail" && fn.values[MaxBooleanOperators] != 3 {
				t.Errorf("trailing operator changed the existing Boolean operand metric: %+v", fn.values)
			}
			delete(want, fn.name)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing declarations: %v", want)
	}
}

func TestStaticCSharpFunctionStructure(t *testing.T) {
	const src = `class Sample {
    int field = 1;
    void Bindings(object value) {
        int a = 0, b = 1;
        a = b;
        var (left, (_, right)) = Pair();
        (a, b) = Pair();
        for (var i = 0; i < 2; i++) { int inner = 3; }
        foreach (var (x, _) in Pairs()) Use(x);
        try { Use(a); } catch (Exception caught) { Use(caught); }
        if (value is string s) Use(s);
        Use(out var other);
        Use(out _);
        void Nested() { int own = 1; Use(own); }
    }
    void NestedLoops(bool a) { for (;;) { if (a) while (a) Use(); } do Use(); while (a); }
    void SiblingLoops(bool a) { if (a) { while (a) Use(); } else { foreach (var x in Items()) Use(x); } }
    int Cases(int value) {
        switch (value) { case 0: case 1: return 1; case 2: return 2; default: break; }
        return value switch { 0 or 1 => 1, 2 => 2, 3 => 3, _ => 0 };
    }
    int SharedCases(int value) {
        switch (value) { case 0: case 1: return 1; case 2: return 2; default: return 0; }
    }
    int NestedCases(int value) {
        switch (value) { case 0: case 1: return value switch { 0 => 1, _ => 2 }; default: return 0; }
    }
    object Chain(object obj) => obj.Run().Field[Offset()].Next(Independent().Step()).Finish();
    object Conditional(object obj) => obj?.Run()?.Field.Next()?.Finish();
    object Constructor() => new Sample().Start().Finish();
    object IndependentArguments() => Pick(A().B(), C().D());
    async Task<object> Wrappers() => (await Get().Run() as Sample)!.Start().Finish();
}`
	result := readCSharpMetrics(t, "structure.cs", ".cs", src)
	want := map[string]map[RuleID]int{
		"Bindings":             {MaxLocalVariables: 10},
		"Nested":               {MaxLocalVariables: 1},
		"NestedLoops":          {MaxNestedLoops: 2},
		"SiblingLoops":         {MaxNestedLoops: 1},
		"Cases":                {MaxSwitchCases: 4},
		"SharedCases":          {MaxSwitchCases: 3},
		"NestedCases":          {MaxSwitchCases: 2},
		"Chain":                {MaxCallChainLength: 3},
		"Conditional":          {MaxCallChainLength: 3},
		"Constructor":          {MaxCallChainLength: 3},
		"IndependentArguments": {MaxCallChainLength: 2},
		"Wrappers":             {MaxCallChainLength: 4},
	}
	for _, fn := range result.functions {
		if expected, exists := want[fn.name]; exists {
			for rule, value := range expected {
				got, known := fn.values[rule]
				if !known || got != value {
					t.Errorf("%s %s = %d (measured %v), want %d", fn.name, rule, got, known, value)
				}
			}
			delete(want, fn.name)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing declarations: %v", want)
	}
}

func TestStaticCSharpPinnedStructure(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const baseBody = `int Review(int value) {
    int a = 0;
    while (a < 10) a++;
    return value switch { 0 => a, _ => Pick().End() };
}`
	const headBody = `int Review(int value) {
    int a = 0, b = 1;
    while (a < 10) { while (b < 10) b++; a++; }
    return value switch { 0 => a, 1 => b, _ => Pick().Next().End() };
}`
	write := func(body string) {
		t.Helper()
		writeFixtureSource(t, filepath.Join(repo, "Sample.cs"), "class Sample {\n"+body+"\n}\n")
		writeFixtureSource(t, filepath.Join(repo, "Sample.csx"), "#r \"missing.dll\"\n#load \"missing.csx\"\n"+body+"\n")
	}
	write(baseBody)
	base := commitFixture(t, repo, "base")
	write(headBody)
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
		MaxCognitiveComplexity: {2, 4}, MaxNestedLoops: {1, 2},
		MaxLocalVariables: {1, 2}, MaxSwitchCases: {2, 3}, MaxCallChainLength: {2, 3},
	}
	policy := DefaultPolicy()
	if len(policy.Rules[CSharp]) == 0 {
		t.Fatal("C# policy is missing")
	}
	for id, values := range want {
		setting, exists := policy.Rules[CSharp][id]
		if !exists {
			t.Errorf("missing C# rule %s", id)
			continue
		}
		setting.Threshold = values[0]
		policy.Rules[CSharp][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != Complete || result.CheckedFiles != 2 || len(result.Findings) != len(want)*2 {
		t.Fatalf("want all five rules in both C# dialects, got status %s, %d files, findings %v", result.Status, result.CheckedFiles, result.Findings)
	}
	for _, finding := range result.Findings {
		values, exists := want[finding.RuleID]
		if !exists || finding.Symbol != "Review" || finding.Base == nil || finding.Head == nil || *finding.Base != values[0] || *finding.Head != values[1] {
			t.Errorf("unexpected finding: %+v", finding)
		}
	}
	for id, values := range want {
		setting := policy.Rules[CSharp][id]
		setting.Threshold = values[1]
		policy.Rules[CSharp][id] = setting
	}
	result, err = selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || len(result.Findings) != 0 {
		t.Fatalf("equal thresholds: status %s, findings %v, error %v", result.Status, result.Findings, err)
	}
}

func TestStaticCSharpBranchChainReceivers(t *testing.T) {
	const source = `class Sample {
    Api Conditional(int x) => (Choose().Check(x) ? Open().Next() : Other()).Close();
    Api Selection(int x) => (Choose().Index(x) switch { 0 => Open().Next(), _ => Other() }).Close();
    Api Coalesce() => (Other() ?? Open().Next()).Close();
    Api Argument(int x) => Use(Choose().Check(x) ? Open().Next() : Other()).Close();
    Api Condition(int x) => (Choose().Check(x) ? Open() : Other()).Close();
    Api Guard(int x) => (Choose().Index(x) switch { 0 when Check().Test() => Open(), _ => Other() }).Close();
}`
	result := readCSharpMetrics(t, "chains.cs", ".cs", source)
	want := map[string]int{"Conditional": 3, "Selection": 3, "Coalesce": 3, "Argument": 2, "Condition": 2, "Guard": 2}
	for _, function := range result.functions {
		if expected, ok := want[function.name]; !ok || function.values[MaxCallChainLength] != expected {
			t.Errorf("%s: chain length %d, want %d", function.name, function.values[MaxCallChainLength], expected)
		}
		delete(want, function.name)
	}
	if len(want) != 0 {
		t.Fatalf("missing functions: %v", want)
	}
}
