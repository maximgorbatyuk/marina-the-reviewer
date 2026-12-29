package staticanalysis

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticCSharpPinnedMetrics(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const original = `namespace Metrics;
partial class Example {
    int Route(int a) => a;
    int Route(string a) => a.Length;
}
`
	const changed = `namespace Metrics;
partial class Example {
    int Route(int a, int b) {
        if (a > 0 && b > 0 && (a > b || b == 4)) {
            while (b < a) b++;
        }
        return b;
    }
    int Route(string a) => a.Length;
}
`
	const scriptDirectives = "#r \"missing-assembly.dll\"\n#load \"missing-script.csx\"\n"
	writeFixtureSource(t, filepath.Join(repo, "Review.cs"), original)
	writeFixtureSource(t, filepath.Join(repo, "Script.csx"), scriptDirectives+"int Evaluate(int a) => a;\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, filepath.Join(repo, "Review.cs"), changed)
	writeFixtureSource(t, filepath.Join(repo, "Script.csx"), scriptDirectives+"int Evaluate(int a) => a > 0 ? a : 0;\n")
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
	for id, threshold := range map[RuleID]int{
		MaxFileLines: 5, MaxFunctionLines: 2, MaxParameters: 1,
		MaxCyclomaticComplexity: 1, MaxNestingDepth: 1, MaxBooleanOperators: 2,
	} {
		setting := policy.Rules[CSharp][id]
		setting.Threshold = threshold
		policy.Rules[CSharp][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != Complete || result.CheckedFiles != 2 {
		t.Fatalf("C# coverage is incomplete: %+v", result.Coverage)
	}
	wanted := map[string]map[RuleID][2]int{
		"Review.cs": {
			MaxFileLines: {5, 10}, MaxFunctionLines: {1, 6}, MaxParameters: {1, 2},
			MaxCyclomaticComplexity: {1, 6}, MaxNestingDepth: {0, 2}, MaxBooleanOperators: {0, 3},
		},
		"Script.csx": {MaxCyclomaticComplexity: {1, 2}},
	}
	for _, finding := range result.Findings {
		want, ok := wanted[finding.Path][finding.RuleID]
		if !ok || finding.Base == nil || finding.Head == nil || *finding.Base != want[0] || *finding.Head != want[1] {
			t.Fatalf("unexpected finding: %+v", finding)
		}
		delete(wanted[finding.Path], finding.RuleID)
	}
	for path, missing := range wanted {
		if len(missing) != 0 {
			t.Errorf("%s missing structural findings: %v", path, missing)
		}
	}
}

func TestStaticCSharpDeclarations(t *testing.T) {
	const source = `#line 900 "generated.cs"
namespace Metrics.Deep;
partial class Envelope<T> {
    // Documentation is outside the constructor.
    public Envelope(int value) {}
    public Envelope(string value) : this(value.Length) {}
    int Count => 1;
    int this[int i] { get => i; set { if (value > 0) Log(); } }
    int Route(object item, params int[] values) {
        // if (item == null) return 0;
        string label = $$"""if && {{item}}""";
        int Local(bool x, bool y) { if (x && y) return 1; return 0; }
        var fn = (bool x, bool y) => x && y;
        if (item is string s && s.Length > 0 || item is > 5) {}
        else if (false) {}
        try {
            for (int i = 0; i < values.Length; i++) { if (true) Log(); }
            return item is > 0 ? values.Length : 0;
        } catch (Exception) { return -1; }
    }
    bool Args(bool a, bool b, bool c, bool d) => Pair(a && b, c || d);
    int Switch(int value) => value switch { 1 => 2, 2 => 3, _ => 0 };
}
`
	result := readCSharpMetrics(t, "decl.cs", ".cs", source)
	if result.codeLines != 20 || len(result.functions) != 10 {
		t.Fatalf("code lines or declarations: %+v", result)
	}
	byName := map[string][]functionMetrics{}
	for _, function := range result.functions {
		if function.owner != "Metrics.Deep.Envelope`1" {
			t.Fatalf("namespace or type identity: %+v", function)
		}
		byName[function.name] = append(byName[function.name], function)
	}
	constructors := byName["Envelope"]
	if len(constructors) != 2 || constructors[0].signature == constructors[1].signature {
		t.Fatalf("overload identities weren't separated: %+v", constructors)
	}
	for _, expected := range []struct {
		name                          string
		line, params, flow, nest, ops int
	}{
		{"Count.get", 7, 0, 1, 0, 0}, {"this[].get", 8, 1, 1, 0, 0}, {"this[].set", 8, 2, 2, 1, 0},
		{"Route", 9, 2, 9, 2, 2}, {"Local", 12, 2, 3, 1, 1}, {"lambda", 13, 2, 2, 0, 1},
		{"Args", 21, 4, 3, 0, 1}, {"Switch", 22, 1, 3, 1, 0},
	} {
		functions := byName[expected.name]
		if len(functions) != 1 {
			t.Fatalf("%s: wanted one implementation, got %+v", expected.name, functions)
		}
		f := functions[0]
		if f.position.StartLine != expected.line || f.values[MaxParameters] != expected.params ||
			f.values[MaxCyclomaticComplexity] != expected.flow || f.values[MaxNestingDepth] != expected.nest || f.values[MaxBooleanOperators] != expected.ops {
			t.Errorf("%s: unexpected measurement: %+v", expected.name, f)
		}
		if f.fingerprint == "" {
			t.Errorf("%s: missing body identity", expected.name)
		}
	}
	for _, name := range []string{"Local", "lambda"} {
		f := byName[name][0]
		if !f.closure || !strings.HasPrefix(f.parent, "Route/") {
			t.Errorf("%s loses its parent overload: %+v", name, f)
		}
	}
}

func TestStaticCSharpAccessorInputs(t *testing.T) {
	const source = `class Example {
    int data;
    int P { get { return data; } set { data = value; } }
    int I { get { return data; } init { data = value; } }
    int this[int k] { get { return data + k; } set { data = value + k; } }
}`
	metrics := readCSharpMetrics(t, "accessors.cs", ".cs", source)
	want := map[string]int{"P.get": 0, "P.set": 1, "I.get": 0, "I.init": 1, "this[].get": 1, "this[].set": 2}
	for _, function := range metrics.functions {
		expected, ok := want[function.name]
		if !ok || function.values[MaxParameters] != expected {
			t.Errorf("%s parameters = %d, want %d", function.name, function.values[MaxParameters], expected)
		}
		delete(want, function.name)
	}
	if len(want) > 0 {
		t.Errorf("missing accessor metrics: %v", want)
	}
}

func TestStaticCSharpSwitchCatchAll(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		complexity   int
	}{
		{"var arm", "int F(object x) => x switch { 1 => 2, var other => 0 };", 2},
		{"discard arm", "int F(object x) => x switch { 1 => 2, _ => 0 };", 2},
		{"grouped var arm", "int F(object x) => x switch { 1 => 2, ((/* total */ var other)) => 0 };", 2},
		{"grouped discard arm", "int F(object x) => x switch { 1 => 2, (_) => 0 };", 2},
		{"guarded var arm", "int F(object x) => x switch { 1 => 2, var other when other != null => 0, _ => -1 };", 4},
		{"guarded grouped var arm", "int F(object x) => x switch { 1 => 2, (var other) when other != null => 0, _ => -1 };", 4},
		{"typed arm", "int F(object x) => x switch { 1 => 2, int other => 0, _ => -1 };", 3},
		{"grouped typed arm", "int F(object x) => x switch { 1 => 2, (int other) => 0, _ => -1 };", 3},
		{"destructuring arm", "int F((int, int) x) => x switch { var (a, b) => a + b };", 2},
		{"var case", "int F(object x) { switch (x) { case 1: return 2; case /* total */ var other: return 0; } }", 2},
		{"grouped var case", "int F(object x) { switch (x) { case 1: return 2; case (var other): return 0; } }", 2},
		{"guarded var case", "int F(object x) { switch (x) { case 1: return 2; case var other /* filter */ when other != null: return 0; default: return -1; } }", 4},
		{"typed case", "int F(object x) { switch (x) { case 1: return 2; case int other: return 0; default: return -1; } }", 3},
		{"destructuring case", "int F((int, int) x) { switch (x) { case var (a, b): return a + b; } }", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metrics := readCSharpMetrics(t, "switch.cs", ".cs", "class Example { "+tc.source+" }")
			if len(metrics.functions) != 1 || metrics.functions[0].values[MaxCyclomaticComplexity] != tc.complexity {
				t.Fatalf("expected complexity %d: %+v", tc.complexity, metrics.functions)
			}
		})
	}
}

func TestStaticCSharpPrimaryConstructorMetrics(t *testing.T) {
	const args = "int a, int b, int c, int d, int e, int f"
	for _, declaration := range []string{"class", "struct", "record", "record struct"} {
		t.Run(declaration, func(t *testing.T) {
			metrics := readCSharpMetrics(t, "primary.cs", ".cs", "public "+declaration+" Example("+args+") { int total = a + b + c + d + e + f; }")
			if len(metrics.functions) != 1 {
				t.Fatalf("missing primary constructor metrics: %+v", metrics)
			}
			ctor := metrics.functions[0]
			if ctor.name != "Example" || ctor.owner != "Example" || ctor.fingerprint != "" || len(ctor.values) != 2 || ctor.values[MaxParameters] != 6 || ctor.values[MaxBooleanParameters] != 0 {
				t.Fatalf("expected only the six constructor parameters: %+v", ctor)
			}
		})
	}
}

func TestStaticCSharpPrimaryConstructorCoverage(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "Packet.cs")
	const five = "int a, int b, int c, int d, int e"
	const six = five + ", int f"
	const primary = "class Packet<T>(" + six + ") {\n    int Route(bool ready) { if (ready) return 1; return 0; }\n}\n"
	writeFixtureSource(t, file, "class Packet<T>("+five+") {\n    int Route(bool ready) => 0;\n}\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, primary)
	head := commitFixture(t, repo, "primary")
	writeFixtureSource(t, file, "class Packet<T> {\n    public Packet("+six+") { if (a > 1) {} }\n    int Route(bool ready) { if (ready) return 1; return 0; }\n}\n")
	explicit := commitFixture(t, repo, "explicit")
	policy := DefaultPolicy()
	setting := policy.Rules[CSharp][MaxCyclomaticComplexity]
	setting.Threshold = 1
	policy.Rules[CSharp][MaxCyclomaticComplexity] = setting
	analyze := func(from, to string) Result {
		t.Helper()
		snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: from, Head: to})
		if err != nil {
			t.Fatal(err)
		}
		selection, err := Select(t.Context(), snapshot)
		if err != nil {
			t.Fatal(err)
		}
		result, err := selection.Analyze(t.Context(), policy)
		if err != nil || len(result.Coverage) != 1 {
			t.Fatalf("review result: %+v, %v", result, err)
		}
		return result
	}
	bodyRules := []RuleID{MaxFunctionLines, MaxCyclomaticComplexity, MaxNestingDepth, MaxBooleanOperators,
		MaxCognitiveComplexity, MaxNestedLoops, MaxLocalVariables, MaxSwitchCases, MaxCallChainLength,
		DuplicateConditions, IdenticalBranches, DuplicateSwitchCases, EmptyCatch, EmptyConditionalBlock, NestedTernaryOperator,
		UnreachableCode, SelfAssignment, UnusedVariable, RedundantBooleanComparison, UnnecessaryElse}
	assertLimits := func(result Result) {
		t.Helper()
		if result.Status != Partial {
			t.Fatalf("primary constructor should limit body coverage: %+v", result)
		}
		wantLimited := make(map[RuleID]bool, len(bodyRules))
		for _, id := range bodyRules {
			wantLimited[id] = true
		}
		for _, rule := range result.Coverage[0].Rules {
			if rule.RuleID == IgnoredError && rule.Status == "not_applicable" && rule.Reason == "syntax_not_applicable" {
				continue
			}
			if wantLimited[rule.RuleID] && rule.Reason != "csharp_primary_constructor_body_unavailable" || !wantLimited[rule.RuleID] && rule.Reason != "" {
				t.Errorf("unexpected coverage: %+v", rule)
			}
		}
	}
	result := analyze(base, head)
	assertLimits(result)
	if len(result.Findings) != 2 || result.Findings[0].RuleID != MaxParameters || result.Findings[0].Symbol != "Packet" ||
		result.Findings[0].Base == nil || *result.Findings[0].Base != 5 || result.Findings[0].Head == nil || *result.Findings[0].Head != 6 ||
		result.Findings[1].RuleID != MaxCyclomaticComplexity || result.Findings[1].Symbol != "Route" {
		t.Fatalf("constructor and ordinary method measurements were not preserved: %+v", result.Findings)
	}
	result = analyze(head, explicit)
	assertLimits(result)
	if len(result.Findings) != 0 {
		t.Fatalf("synthetic Base body caused a finding: %+v", result.Findings)
	}
	for _, id := range bodyRules {
		setting := policy.Rules[CSharp][id]
		setting.Enabled = false
		policy.Rules[CSharp][id] = setting
	}
	result = analyze(base, head)
	if result.Status != Complete || len(result.Findings) != 1 || result.Findings[0].RuleID != MaxParameters {
		t.Fatalf("disabled rules changed coverage: %+v", result)
	}
}

func TestStaticCSharpScriptAndCoverage(t *testing.T) {
	const source = "  #r \"never-loaded.dll\" // local reference\r\n#load \"missing-script.csx\"\r\n" +
		"// comment\r\nint Evaluate(int n) { if (n > 0) return n; return 0; }\r\n" +
		"if (Evaluate(1) > 0) { Evaluate(2); }\r\n"
	result := readCSharpMetrics(t, "example.csx", ".csx", source)
	if result.codeLines != 2 || len(result.functions) != 2 {
		t.Fatalf("script lines or functions: %+v", result)
	}
	for i, name := range []string{"Evaluate", "top-level statements"} {
		function := result.functions[i]
		if function.name != name || function.position.StartLine != i+4 || function.values[MaxCyclomaticComplexity] != 2 {
			t.Fatalf("script function %d: %+v", i, function)
		}
	}
	unicode := readCSharpMetrics(t, "unicode.cs", ".cs", "class Café { int F() => 1; }\n")
	if len(unicode.functions) != 1 || unicode.functions[0].position != (Range{1, 14, 1, 27}) {
		t.Fatalf("physical Unicode range: %+v", unicode.functions)
	}
	for _, test := range []struct{ name, suffix, input, reason string }{
		{"malformed", ".cs", "class C { int F() { return (1; } }\n", "csharp_syntax_incomplete"},
		{"script outside dialect", ".cs", source, "csharp_syntax_incomplete"},
		{"malformed script directive", ".csx", "#load \"name.csx\" + invalid\nint F() => 1;\n", "csharp_syntax_incomplete"},
		{"conditional compilation", ".cs", "#if TARGET\nclass C {}\n#endif\n", "csharp_conditional_compilation"},
		{"bytes", ".cs", strings.Repeat(" ", maxCSharpSourceBytes+1), "structural_budget_limit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			result, err := parseCSharpMetrics(t.Context(), &review.SourceSnapshot{Path: "sample" + test.suffix, Content: test.input}, test.suffix)
			if err != nil || result.complete || result.reason != test.reason {
				t.Fatalf("coverage: %+v, error=%v", result, err)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := parseCSharpMetrics(ctx, &review.SourceSnapshot{Path: "example.csx", Content: source}, ".csx"); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-cancelled parse returned %v", err)
	}
}

func TestStaticCSharpMoveAndCopy(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const header = "namespace Metrics;\npartial class Owner {\n"
	const body = "    int M(int a) { if (a > 0) return a; return 0; }\n"
	const other = "    int Anchor() => 0;\n"
	oldFile, newFile := filepath.Join(repo, "Old.cs"), filepath.Join(repo, "New.cs")
	writeFixtureSource(t, oldFile, header+body+other+"}\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, oldFile, header+other+"}\n")
	writeFixtureSource(t, newFile, header+strings.Replace(body, "if (", "if(", 1)+"}\n")
	moved := commitFixture(t, repo, "move")
	writeFixtureSource(t, oldFile, header+other+strings.Replace(body, "M(", "Copy(", 1)+"}\n")
	copied := commitFixture(t, repo, "copy")
	policy := DefaultPolicy()
	settings := policy.Rules[CSharp][MaxCyclomaticComplexity]
	settings.Threshold = 1
	policy.Rules[CSharp][MaxCyclomaticComplexity] = settings
	analyze := func(from, to string) Result {
		t.Helper()
		snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: from, Head: to})
		if err != nil {
			t.Fatal(err)
		}
		selected, err := Select(t.Context(), snapshot)
		if err != nil {
			t.Fatal(err)
		}
		result, err := selected.Analyze(t.Context(), policy)
		if err != nil || result.Status != Complete {
			t.Fatalf("C# comparison incomplete: %+v, %v", result.Coverage, err)
		}
		return result
	}
	if result := analyze(base, moved); len(result.Findings) != 0 {
		t.Fatalf("a moved method was treated as new: %+v", result.Findings)
	}
	result := analyze(moved, copied)
	if len(result.Findings) != 2 || result.Findings[0].RuleID != DuplicateMethods || result.Findings[0].Symbol != "Copy" ||
		result.Findings[1].RuleID != MaxCyclomaticComplexity || result.Findings[1].Symbol != "Copy" || result.Findings[1].Base != nil {
		t.Fatalf("a newly copied method was missed: %+v", result.Findings)
	}
}

func readCSharpMetrics(t *testing.T, path, suffix, source string) sourceMetrics {
	t.Helper()
	result, err := parseCSharpMetrics(t.Context(), &review.SourceSnapshot{Path: path, Content: source}, suffix)
	if err != nil || !result.complete {
		t.Fatalf("C# parse incomplete: %+v, %v", result, err)
	}
	return result
}
