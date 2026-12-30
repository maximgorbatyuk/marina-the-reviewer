package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticJavaStructurePinned(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "Sample.java")
	const stable = `    void stable(Api api, boolean ready) {
        if (ready) { if (ready) { if (ready) return; } }
        api.open().get().close();
    }
}

`
	writeFixtureSource(t, path, `class Sample {
    void work(Api api, boolean ready) {
        int value = 0;
        while (ready) { break; }
        if (ready) return;
        switch (value) { default: break; }
        api.open();
    }
`+stable)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, `class Sample {
    void work(Api api, boolean ready) {
        int value = 0, other = 0;
        for (int i = 0; i < 2; i++) {
            while (ready) {
                if (ready) break;
                break;
            }
        }
        switch (value) {
            case 0:
            case 1:
                value++;
                break;
            default: other--;
        }
        api.open().get().close();
    }
`+stable)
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
		"MAX_COGNITIVE_COMPLEXITY": {3, 7}, "MAX_NESTED_LOOPS": {1, 2}, "MAX_LOCAL_VARIABLES": {1, 3},
		"MAX_SWITCH_CASES": {1, 2}, "MAX_CALL_CHAIN_LENGTH": {1, 3},
	}
	policy := DefaultPolicy()
	for id := range policy.Rules[Java] {
		setting := policy.Rules[Java][id]
		setting.Enabled = false
		policy.Rules[Java][id] = setting
	}
	for id, values := range want {
		if setting, exists := policy.Rules[Java][id]; exists {
			setting.Enabled, setting.Threshold = true, values[0]
			policy.Rules[Java][id] = setting
		}
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || len(report.Findings) != len(want) {
		t.Fatalf("expected five structural regressions, got %s %+v (%v)", report.Status, report.Findings, err)
	}
	for _, finding := range report.Findings {
		values, ok := want[finding.RuleID]
		if !ok || finding.Symbol != "work" || finding.Base == nil || *finding.Base != values[0] || finding.Head == nil || *finding.Head != values[1] {
			t.Fatalf("unexpected Java structural finding: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
}

func TestStaticJavaCognitiveStructure(t *testing.T) {
	result := readJavaMetrics(t, `class Sample {
    void nested(boolean one, boolean two, boolean three) {
        if (one) { if (two) { if (three) return; } }
    }
    void early(boolean one, boolean two, boolean three) {
        if (!one) return;
        if (!two) return;
        if (!three) return;
    }
    void branches(boolean one, boolean two) {
        Runnable task = () -> { if (one) { if (two) return; } };
        if (one) return; else if (two) return; else return;
    }
    int guarded(Object input, boolean a, boolean b, boolean c, boolean d) {
        try {
            return switch (input) {
                case String text when a && b -> a && (b || c) && d ? 1 : 2;
                default -> 0;
            };
        } catch (RuntimeException ex) {
            return choose(a && b, c || d) ? 3 : 4;
        }
    }
    boolean sequences(boolean a, boolean b, boolean c, boolean d) {
        return a && b && (c || d) || choose(a && b, c && d);
    }
    boolean comparison(boolean a, boolean b, boolean c, boolean d) {
        return ((a && b) == (c && d));
    }
    boolean connected(boolean a, boolean b, boolean c) {
        return a && (b && c);
    }
}
`)
	want := map[string]int{"nested": 6, "early": 3, "branches": 3, "lambda": 3, "guarded": 14, "sequences": 4, "comparison": 2, "connected": 1}
	if len(result.functions) != len(want) {
		t.Fatalf("unexpected callable bodies: %+v", result.functions)
	}
	for _, function := range result.functions {
		if expected, ok := want[function.name]; !ok || function.values[MaxCognitiveComplexity] != expected {
			t.Errorf("%s: cognitive complexity %d, want %d", function.name, function.values[MaxCognitiveComplexity], expected)
		}
		if function.name == "comparison" && function.values[MaxBooleanOperators] != 2 {
			t.Errorf("comparison: maximum logical operator count changed, got %d, want 2", function.values[MaxBooleanOperators])
		}
		delete(want, function.name)
	}
}

func TestStaticJavaLoopsBindingsAndCases(t *testing.T) {
	result := readJavaMetrics(t, `class Sample {
    void bindings(Iterable<Object> items, Object value, Resource existing) {
        int first = 0, second = 1;
        { int shadow = 0; }
        { int shadow = 1; }
        for (int j = 0, k = 1; j < k; j++) {}
        for (Object each : items) {}
        try (Resource resource = make(); existing) {} catch (RuntimeException caught) {}
        if (value instanceof String text) {}
        if (value instanceof Pair(String left, Pair(String nested, _))) {}
        int _ = 4;
        Runnable task = () -> { int inside = 1; };
    }
    void independent(boolean choice) {
        if (choice) {
            while (choice) { break; }
        } else {
            do { break; } while (choice);
        }
    }
    void nested(Iterable<Object> items, boolean choice) {
        for (Object item : items) {
            if (choice) {
                while (choice) {
                    do { break; } while (choice);
                    break;
                }
            }
        }
    }
    void choices(int value) {
        switch (value) {
            case 0:
            case 1:
                value++;
                break;
            default:
                value--;
        }
        switch (value) {
            case 0, 1 -> use();
            case 2 -> use();
            default -> {}
        }
    }
}
`)
	want := map[string][3]int{"bindings": {1, 13, 0}, "lambda": {0, 1, 0}, "independent": {1, 0, 0}, "nested": {3, 1, 0}, "choices": {0, 0, 3}}
	if len(result.functions) != len(want) {
		t.Fatalf("unexpected callable bodies: %+v", result.functions)
	}
	for _, function := range result.functions {
		got := [3]int{function.values[MaxNestedLoops], function.values[MaxLocalVariables], function.values[MaxSwitchCases]}
		if expected, ok := want[function.name]; !ok || got != expected {
			t.Errorf("%s: loops, locals, cases = %v, want %v", function.name, got, expected)
		}
		delete(want, function.name)
	}
}

func TestStaticJavaCallChainReceivers(t *testing.T) {
	result := readJavaMetrics(t, `class Sample {
    void fields(Api api) { ((Api) api.open().field).next().close(); }
    void index(Api api) { api.open().field[api.choose().index()].next().close(); }
    void arguments(Api api) { api.consume(api.first().second(), api.third().fourth()); }
    void constructor() { new Builder().open().close(); }
    void qualified() { owner().new Inner().close(); }
    void conditional(Api api, boolean condition) { (condition ? api.open().next() : api.get()).close(); }
    void selected(Api api, int val) { (switch (api.choose().index(val)) { case 0 -> api.open().next(); default -> api.get(); }).close(); }
    void yielded(Api api, int val) { (switch (val) { case 0 -> { yield api.open().next(); } default -> api.get(); }).close(); }
    void selectedArgument(Api api, int val) { use(switch (val) { case 0 -> api.open().next(); default -> api.get(); }).close(); }
    void selectionInput(Api api, int val) { (switch (api.choose().index(val)) { case 0 when api.test().valid() -> api.open(); default -> api.get(); }).close(); }
    void separateStatement(Api api, int val) {
        (switch (val) { case 0 -> { api.open().next(); yield api.get(); } default -> api.get(); }).close();
    }
    void nestedStatement(Api api, int val) {
        (switch (val) { case 0 -> { switch (val) { case 0: yield api.open().next(); default: yield api.get(); } } default -> api.get(); }).close();
    }
    void reference(Api api) { Runnable fn = api::close; }
}
`)
	want := map[string]int{"fields": 3, "index": 3, "arguments": 2, "constructor": 3, "qualified": 3, "conditional": 3, "reference": 0,
		"selected": 3, "yielded": 3, "selectedArgument": 2, "selectionInput": 2, "separateStatement": 2, "nestedStatement": 3}
	if len(result.functions) != len(want) {
		t.Fatalf("unexpected callable bodies: %+v", result.functions)
	}
	for _, function := range result.functions {
		if expected, ok := want[function.name]; !ok || function.values[MaxCallChainLength] != expected {
			t.Errorf("%s: call chain %d, want %d", function.name, function.values[MaxCallChainLength], expected)
		}
		delete(want, function.name)
	}
}

func TestStaticJavaSwitchDefaultBody(t *testing.T) {
	result := readJavaMetrics(t, `class Sample {
    void emptyDefault(int x) { switch (x) { case 0: case 1: use(); break; default: /* no statements */ } }
    void realDefault(int x) { switch (x) { case 0: case 1: use(); break; default: use(); } }
    void terminalCase(int x) { switch (x) { case 0: case 1: use(); break; case 2: } }
    void explicitEmpty(int x) { switch (x) { case 0 -> use(); default -> { } } }
}`)
	want := map[string]int{"emptyDefault": 1, "realDefault": 2, "terminalCase": 2, "explicitEmpty": 2}
	for _, function := range result.functions {
		if expected, ok := want[function.name]; !ok || function.values[MaxSwitchCases] != expected {
			t.Errorf("%s: switch cases %d, want %d", function.name, function.values[MaxSwitchCases], expected)
		}
		delete(want, function.name)
	}
	if len(want) != 0 {
		t.Fatalf("missing functions: %v", want)
	}
}
