package staticanalysis

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticGoMetrics(t *testing.T) {
	t.Run("physical lines and generic receiver", func(t *testing.T) {
		source := strings.Join([]string{
			"package example",
			"// Text containing && and ||.",
			"/* Comment only",
			"   if a && b {} */",
			"",
			"//line other.go:5000",
			"func (*box[T]) Work(a, b int, rest ...string) (out int) {",
			"  const café = `&& if",
			"  ",
			"// inside raw text",
			"`",
			"  if a > b { // comment after code",
			"    return a",
			"  } else if a == b {",
			"    return b",
			"  }",
			"  return 0",
			"}",
		}, "\r\n") + "\r\n"
		result := mustGoMetrics(t, source)
		if result.packageName != "example" || result.codeLines != 12 || len(result.functions) != 1 {
			t.Fatalf("unexpected measurement: %+v", result)
		}
		fn := result.functions[0]
		if fn.owner != "box" || fn.name != "Work" || fn.closure || fn.position != (Range{7, 1, 18, 2}) {
			t.Fatalf("unexpected declaration or physical range: %+v", fn)
		}
		assertGoMetric(t, fn, MaxFunctionLines, 11)
		assertGoMetric(t, fn, MaxParameters, 3)
		assertGoMetric(t, fn, MaxCyclomaticComplexity, 3)
		assertGoMetric(t, fn, MaxNestingDepth, 1)
		assertGoMetric(t, fn, MaxBooleanOperators, 0)
	})

	t.Run("nested control flow and closures", func(t *testing.T) {
		source := `package example
func outer(a, b, c, d bool) {
    if a && (b || c) {
    outerLoop:
        for range []int{1} {
            switch 1 {
            case 1, 2:
                select {
                case <-ch:
                    if d { break outerLoop }
                default:
                }
            default:
            }
        }
    } else if a {
    }
    _ = func(x bool) { for x { if x && a || b && (c || d) { return } } }
}
`
		result := mustGoMetrics(t, source)
		if len(result.functions) != 2 || result.functions[0].name != "outer" || !result.functions[1].closure || result.functions[1].parent != "outer" {
			t.Fatalf("unexpected function ownership: %+v", result.functions)
		}
		outer, literal := result.functions[0], result.functions[1]
		assertGoMetric(t, outer, MaxCyclomaticComplexity, 9)
		assertGoMetric(t, outer, MaxNestingDepth, 5)
		assertGoMetric(t, outer, MaxBooleanOperators, 2)
		assertGoMetric(t, literal, MaxFunctionLines, 1)
		assertGoMetric(t, literal, MaxParameters, 1)
		assertGoMetric(t, literal, MaxCyclomaticComplexity, 7)
		assertGoMetric(t, literal, MaxNestingDepth, 2)
		assertGoMetric(t, literal, MaxBooleanOperators, 4)
	})

	t.Run("expression boundaries and shallow siblings", func(t *testing.T) {
		result := mustGoMetrics(t, `package example
func longest(a, b, c, d, e bool) {
    first, second := a && b || c, d && e
    if !(first && (a || b) && ((c && d) != e)) {}
    call(a && b, c && d || e)
    _ = second
}
func siblings(a, b, c, d bool) { _ = call(a && b, c && d) }
func separate(v any) {
    switch v.(type) { case int, string: default: }
    for i := 0; i < 2; i++ {}
    for range []int{} {}
}
func straight(a, b, c int, rest ...int) int {
    result := a + b
    result += c
    _ = rest
    return result
}
`)
		assertGoMetric(t, result.functions[0], MaxBooleanOperators, 4)
		assertGoMetric(t, result.functions[0], MaxCyclomaticComplexity, 12)
		assertGoMetric(t, result.functions[1], MaxBooleanOperators, 1)
		assertGoMetric(t, result.functions[2], MaxCyclomaticComplexity, 4)
		assertGoMetric(t, result.functions[2], MaxNestingDepth, 1)
		assertGoMetric(t, result.functions[3], MaxFunctionLines, 6)
		assertGoMetric(t, result.functions[3], MaxParameters, 4)
		assertGoMetric(t, result.functions[3], MaxCyclomaticComplexity, 1)
		assertGoMetric(t, result.functions[3], MaxNestingDepth, 0)
	})

	t.Run("identity and unicode columns", func(t *testing.T) {
		const line = `var example = func() { _ = "é"; _ = func() {} }`
		first := mustGoMetrics(t, `package example
func run(a, b int) int { return a + b }
`+line+"\n")
		second := mustGoMetrics(t, `package example
//line elsewhere:44
func moved(x int, y int) (out int) {
    // A comment and an explicit semicolon do not change the body.
    return a + b;
}
`)
		third := mustGoMetrics(t, "package example\nfunc moved(x, y int) int { return a - b }\n")
		main := first.functions[0]
		if main.signature == "" || main.fingerprint == "" || main.signature != second.functions[0].signature || main.fingerprint != second.functions[0].fingerprint || main.fingerprint == third.functions[0].fingerprint {
			t.Fatalf("unstable or identical normalized function identities: %+v %+v %+v", main, second.functions[0], third.functions[0])
		}
		if len(first.functions) != 3 || first.functions[1].parent != "example" || first.functions[2].parent != "example/literal1" {
			t.Fatalf("unexpected global and nested closure ownership: %+v", first.functions)
		}
		start := utf8.RuneCountInString(line[:strings.LastIndex(line, "func")]) + 1
		if got := first.functions[2].position; got != (Range{3, start, 3, start + len("func() {}")}) {
			t.Fatalf("unexpected physical character columns: %+v, start %d", got, start)
		}
	})

	t.Run("nested body identity", func(t *testing.T) {
		const base = "package example\nfunc f() { _ = func() int { return 1 } }\n"
		baseResult := mustGoMetrics(t, base)
		moved := mustGoMetrics(t, "package example\nfunc g() {\n _ = func() int {\n // body comment\n return 1\n }\n}\n")
		updated := mustGoMetrics(t, strings.Replace(base, "return 1", "return 2", 1))
		for i := range baseResult.functions {
			fingerprint := baseResult.functions[i].fingerprint
			if fingerprint != moved.functions[i].fingerprint || fingerprint == updated.functions[i].fingerprint {
				t.Errorf("function %d fingerprint lost nested identity", i)
			}
		}
	})

	t.Run("syntax and cancellation", func(t *testing.T) {
		input := &review.SourceSnapshot{Path: "sample.go", Content: "package example\nfunc broken() { var = 1 }\n"}
		result, err := parseGoMetrics(t.Context(), input)
		if err != nil || result.complete || len(result.functions) != 0 {
			t.Fatalf("syntax error must leave structural coverage limited: %+v %v", result, err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := parseGoMetrics(ctx, input); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation should take precedence over syntax: %v", err)
		}
		oversized := &review.SourceSnapshot{Path: "sample.go", Content: "package example\n" + strings.Repeat("\n", maxGoSourceBytes)}
		if result, err := parseGoMetrics(t.Context(), oversized); err != nil || result.complete {
			t.Fatalf("oversized input must leave structural coverage limited: %+v %v", result, err)
		}
	})
}

func TestStaticGoLiteralExpressionBoundaries(t *testing.T) {
	result := mustGoMetrics(t, `package demo
func elements(a,b,c,d,e,f,g,h bool) { _ = []bool{a&&b,c||d,e&&f,g||h} }
func keyed(a,b,c,d bool) { _ = map[bool]bool{a&&b:c||d} }
func nested(a,b,c,d,e,f bool) { _ = []bool{(a&&b)||(c&&d),e&&f} }
func continued(a,b,c,d,e bool) { _ = ((a&&b)||c)&&(d||e) }
`)
	for i, want := range []struct{ expressions, cyclomatic int }{{1, 5}, {1, 3}, {3, 5}, {4, 5}} {
		assertGoMetric(t, result.functions[i], MaxBooleanOperators, want.expressions)
		assertGoMetric(t, result.functions[i], MaxCyclomaticComplexity, want.cyclomatic)
	}
}

func TestStaticGoLiteralConversionScope(t *testing.T) {
	result := mustGoMetrics(t, `package demo
type Hook func() Hook
var converted = func(f Hook) { Hook(f)()() }
var shadowed = func(Hook func() Hook) { Hook()() }
func outer(Hook func() Hook) { _ = func() { Hook()() } }
`)
	want := []int{2, 2, 0, 2}
	if len(result.functions) != len(want) {
		t.Fatalf("functions = %d, want %d", len(result.functions), len(want))
	}
	for i, calls := range want {
		assertGoMetric(t, result.functions[i], MaxCallChainLength, calls)
	}
}

func TestStaticGoIndexExpressionBoundaries(t *testing.T) {
	result := mustGoMetrics(t, `package demo
type fourMaps map[bool]map[bool]map[bool]map[bool]bool
func indexes(m fourMaps, a, b, c, d, e, f, g, h bool) bool {
    return m[a&&b][c||d][e&&f][g||h]
}
func connected(m map[bool]bool, a, b, c, d bool) bool {
    return (a && b) || m[c&&d]
}
func comparison(a, b, c, d bool) bool {
    return (a && b) == (c || d)
}
func sliceBounds(s []int, m map[bool]int, a, b, c, d, e, f bool) []int {
    return s[m[a&&b]:m[c||d]:m[e&&f]]
}
func asserted(m map[bool]any, a, b, c, d bool) bool {
    return m[a&&b].(map[bool]bool)[c||d]
}
func complexKey(m map[bool]bool, a, b, c, d, e bool) bool {
    return m[((a && b) || c) && (d || e)]
}
`)
	policy := DefaultPolicy().Rule(Go, MaxBooleanOperators)
	for i, want := range []struct {
		operators, complexity int
		finding               bool
	}{{1, 5, false}, {2, 4, false}, {2, 3, false}, {1, 4, false}, {1, 3, false}, {4, 5, true}} {
		function := result.functions[i]
		assertGoMetric(t, function, MaxBooleanOperators, want.operators)
		assertGoMetric(t, function, MaxCyclomaticComplexity, want.complexity)
		_, found := structuralMetricFinding(MaxBooleanOperators, policy, function.position, nil, function.values[MaxBooleanOperators])
		if found != want.finding {
			t.Errorf("%s: default policy finding = %t, want %t", function.name, found, want.finding)
		}
	}
}

func TestStaticGoSignatureBounded(t *testing.T) {
	t.Run("grouped parameters", func(t *testing.T) {
		const count = 2000
		names := make([]string, count)
		for i := range names {
			names[i] = "arg" + strconv.Itoa(i)
		}
		longType := strings.Repeat("T", 16<<10)
		source := "package demo\nfunc grouped(" + strings.Join(names, ",") + " " + longType + ") {}\n"
		function := mustGoMetrics(t, source).functions[0]
		assertGoMetric(t, function, MaxParameters, count)
		if size := len(function.signature); size == 0 || size > len(source) {
			t.Fatalf("%d source bytes yielded %d signature bytes", len(source), size)
		}
	})
	t.Run("nested types", func(t *testing.T) {
		const depth = 1000
		nestedType := strings.Repeat("struct{x ", depth) + "int" + strings.Repeat("}", depth)
		source := "package demo\nfunc nested(x " + nestedType + ") {}\n"
		function := mustGoMetrics(t, source).functions[0]
		assertGoMetric(t, function, MaxParameters, 1)
		if size := len(function.signature); size == 0 || size > len(source) {
			t.Fatalf("%d source bytes yielded %d signature bytes", len(source), size)
		}
	})
	t.Run("canonical parameter sections", func(t *testing.T) {
		result := mustGoMetrics(t, `package demo
func grouped(a, b struct{x int; y string}, c string) (d, e int) { return }
func split(a struct {
 x int
 y string
}, b struct{x int;y string;}, c string) (d int, e int) { return }
func reordered(c string, a, b struct{x int;y string}) (d, e int) { return }
func different(a, b struct{x int;y bool}, c string) (d, e int) { return }
func fewer(a struct{x int;y string}, c string) (d, e int) { return }
func sections(a, b struct{x int;y string}, c string, d int) (e int) { return }
`)
		first := result.functions[0].signature
		if first != result.functions[1].signature {
			t.Fatal("grouping equivalent types or formatting changed the signature")
		}
		for _, function := range result.functions[2:] {
			if first == function.signature {
				t.Errorf("signature lost the distinction for %s", function.name)
			}
		}
	})
}

func mustGoMetrics(t *testing.T, source string) sourceMetrics {
	t.Helper()
	result, err := parseGoMetrics(t.Context(), &review.SourceSnapshot{Path: "sample.go", Content: source})
	if err != nil || !result.complete {
		t.Fatalf("expected complete Go metrics: %+v %v", result, err)
	}
	return result
}

func assertGoMetric(t *testing.T, function functionMetrics, rule RuleID, want int) {
	t.Helper()
	if got, ok := function.values[rule]; !ok || got != want {
		t.Errorf("%s: got %s=%d (present=%t), want %d", function.name, rule, got, ok, want)
	}
}
