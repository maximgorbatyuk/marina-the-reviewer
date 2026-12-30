package staticanalysis

import (
	"context"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticWebChoiceChain(t *testing.T) {
	tests := []struct {
		name, expression string
		chain            int
	}{
		{"conditional", "(flag ? start().next() : fallback()).finish()", 3},
		{"nullish", "(start().next() ?? fallback()).finish()", 3},
		{"conjunction", "(flag && start().next()).finish()", 3},
		{"disjunction", "(start().next() || fallback()).finish()", 3},
		{"comparison", "(start().next() === other()).finish()", 2},
		{"arithmetic", "(start().next() + other()).finish()", 2},
		{"condition", "(check().next() ? one() : two()).finish()", 2},
		{"argument", "finish(start().next())", 2},
	}
	for _, suffix := range []string{".js", ".ts"} {
		for _, test := range tests {
			t.Run(suffix+"/"+test.name, func(t *testing.T) {
				source := "function measure(flag) { return " + test.expression + "; }\n"
				values := measureStructureFixture(t, suffix, source)
				if got := values[MaxCallChainLength]; got != test.chain {
					t.Errorf("chain = %d, want %d", got, test.chain)
				}
			})
		}
	}
}

func TestStaticDefaultBranchBodies(t *testing.T) {
	webTests := []struct {
		name, clauses string
		branches      int
	}{
		{"empty-default", "case 1: use(); break; default: ;", 1},
		{"own-default", "case 1: use(); break; default: fallback();", 2},
		{"shared-default", "default: case 1: use(); break;", 1},
		{"pending-case", "case 1: use(); break; default: case 2:", 2},
	}
	for _, suffix := range []string{".js", ".ts"} {
		for _, test := range webTests {
			t.Run(suffix+"/"+test.name, func(t *testing.T) {
				source := "function measure(x) { switch (x) { " + test.clauses + " } }\n"
				if got := measureStructureFixture(t, suffix, source)[MaxSwitchCases]; got != test.branches {
					t.Errorf("branches = %d, want %d", got, test.branches)
				}
			})
		}
	}
	goTests := []struct {
		name, statement string
		branches        int
	}{
		{"empty-switch-default", "switch x { case 1: use(); default: ; }", 1},
		{"own-switch-default", "switch x { case 1: use(); default: fallback() }", 2},
		{"shared-switch-body", "switch x { case 1: fallthrough; case 2, 3: use(); default: }", 1},
		{"empty-select-default", "select { case <-ch: use(); default: }", 1},
		{"own-select-default", "select { case <-ch: use(); default: fallback() }", 2},
	}
	for _, test := range goTests {
		t.Run(test.name, func(t *testing.T) {
			source := "package fixture\nfunc measure(x int, ch chan int) { " + test.statement + " }\n"
			if got := measureStructureFixture(t, ".go", source)[MaxSwitchCases]; got != test.branches {
				t.Errorf("branches = %d, want %d", got, test.branches)
			}
		})
	}
}

func TestStaticGoConversionChain(t *testing.T) {
	declarations := "package fixture\ntype Hook func() Hook\ntype Item interface{ One() Item }\n"
	tests := []struct {
		name, declaration string
		chain             int
	}{
		{"named", "func measure(f Hook) { Hook(f)()() }", 2},
		{"slice", "func measure(items func() []Item) { []Item(items())[0].One().One() }", 3},
		{"shadowed", "func measure(Hook func() func() func()) { Hook()()() }", 3},
		{"before-short-shadow", "func measure(f Hook) { Hook, ignored := Hook(f)()(), 0; _, _ = Hook, ignored }", 2},
		{"before-var-shadow", "func measure(f Hook) { var Hook = Hook(f)()(); _ = Hook }", 2},
		{"before-range-shadow", "func measure(f Hook) { for Hook := range sequence(Hook(f)()()) { _ = Hook } }", 2},
		{"after-block-shadow", "func measure(f Hook) { { Hook := f; _ = Hook }; Hook(f)()() }", 2},
		{"unresolved", "func measure(f any) { Unknown(f)()() }", 3},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := measureStructureFixture(t, ".go", declarations+test.declaration)[MaxCallChainLength]; got != test.chain {
				t.Errorf("chain = %d, want %d", got, test.chain)
			}
		})
	}
}

func measureStructureFixture(t *testing.T, suffix, code string) map[RuleID]int {
	t.Helper()
	source := &review.SourceSnapshot{Path: "structure" + suffix, Content: code}
	parse := parseJavaScriptMetrics
	switch suffix {
	case ".ts":
		parse = parseTypeScriptMetrics
	case ".go":
		parse = func(ctx context.Context, source *review.SourceSnapshot, _ string) (sourceMetrics, error) {
			return parseGoMetrics(ctx, source)
		}
	}
	metrics, err := parse(t.Context(), source, suffix)
	if err != nil || !metrics.complete || len(metrics.functions) != 1 {
		t.Fatalf("metrics = %#v, %v", metrics, err)
	}
	return metrics.functions[0].values
}
