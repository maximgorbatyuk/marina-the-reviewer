package staticanalysis

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticJavaScriptMetricDelta(t *testing.T) {
	result := webMetricDelta(t, "sample.mjs", JavaScript,
		"export const render = a => a;\n",
		"export const render = (a, b) => a + b;\n")
	assertWebParameterDelta(t, result, JavaScript, "render")
}

func webMetricDelta(t *testing.T, name string, language Language, prior, next string) Result {
	t.Helper()
	return webMetricFiles(t, language, map[string]string{name: prior}, map[string]string{name: next})
}

func webMetricFiles(t *testing.T, language Language, prior, next map[string]string) Result {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	for name, content := range prior {
		writeFixtureSource(t, filepath.Join(repo, name), content)
	}
	base := commitFixture(t, repo, "before")
	for name, content := range next {
		writeFixtureSource(t, filepath.Join(repo, name), content)
	}
	head := commitFixture(t, repo, "after")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for _, rule := range semanticRuleIDs() {
		setting := policy.Rule(language, rule)
		setting.Enabled = false
		policy.Rules[language][rule] = setting
	}
	boolean := policy.Rule(language, MaxBooleanParameters)
	boolean.Enabled = false
	policy.Rules[language][MaxBooleanParameters] = boolean
	setting := policy.Rule(language, MaxParameters)
	setting.Threshold = 1
	policy.Rules[language][MaxParameters] = setting
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func assertWebParameterDelta(t *testing.T, result Result, language Language, symbol string) {
	t.Helper()
	if result.Status != Complete || len(result.Findings) != 1 {
		t.Fatalf("want one metric regression with complete coverage, got %s: %+v", result.Status, result.Findings)
	}
	finding := result.Findings[0]
	if finding.RuleID != MaxParameters || finding.Language != language || finding.Symbol != symbol ||
		finding.Base == nil || *finding.Base != 1 || finding.Head == nil || *finding.Head != 2 || finding.Delta == nil || *finding.Delta != 1 {
		t.Fatalf("incorrect parameter delta: %+v", finding)
	}
}

func TestStaticJavaScriptSyntaxMetrics(t *testing.T) {
	source := "#!/usr/bin/env node\n" + `export class Row {
  constructor({x}, [y]) {
    this.value = x ?? y;
  }
  run(a, b, c) {
    // if, case, &&, || and ?. in prose
    const text = ` + "`if && || <Pane>`" + `;
    const f = (n, m) => n && m ? 1 : 0;
    switch (a) {
      case 0:
        if (a && b || c) { return f(a, b); }
        else if (c) { return c; }
        break;
      default:
        try { return this.value?.step?.(c); }
        catch (e) { return (a && b) ? text : c; }
    }
  }
}
`
	metrics, err := parseJavaScriptMetrics(t.Context(), &review.SourceSnapshot{Content: source}, ".js")
	if err != nil || !metrics.complete || metrics.codeLines != 18 || len(metrics.functions) != 3 {
		t.Fatalf("unexpected JavaScript source measurement: %+v, %v", metrics, err)
	}
	assertWebFunction(t, metrics.functions[0], "Row", "constructor", "", Range{3, 3, 5, 4}, 3, 2, 2, 0, 0)
	assertWebFunction(t, metrics.functions[1], "Row", "run", "", Range{6, 3, 19, 4}, 13, 3, 11, 3, 2)
	assertWebFunction(t, metrics.functions[2], "Row", "f", "run", Range{9, 15, 9, 39}, 1, 2, 3, 1, 1)
}

func TestStaticJavaScriptDialectMetrics(t *testing.T) {
	for _, tc := range []struct {
		suffix, source, name              string
		parameters, complexity, operators int
	}{
		{".js", "/* é */ const pick = a => a;\n", "pick", 1, 1, 0},
		{".mjs", "export const pick = a => a?.ready;\n", "pick", 1, 2, 0},
		{".cjs", "module.exports = function (a, b) { return a || b; };\n", "module.exports", 2, 2, 1},
		{".jsx", "const View = ({name}, ...rest) => <Pane data=\"if && ||\">if <Title show={name && !!rest}/></Pane>;\n", "View", 2, 2, 1},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			result, err := parseJavaScriptMetrics(t.Context(), &review.SourceSnapshot{Content: tc.source}, tc.suffix)
			if err != nil || !result.complete || len(result.functions) != 1 || result.codeLines != 1 {
				t.Fatalf("unexpected dialect result: %+v, %v", result, err)
			}
			function := result.functions[0]
			assertWebFunction(t, function, "", tc.name, "", function.position, 1, tc.parameters, tc.complexity, 0, tc.operators)
			if tc.suffix == ".js" && function.position.StartColumn != 22 {
				t.Fatalf("the Unicode character shifted the function column: %+v", function.position)
			}
		})
	}
}

func TestStaticJavaScriptExpressionBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, expression      string
		complexity, operators int
	}{
		{"arguments", "run((a && b), c || d)", 3, 1},
		{"array entries", "[a && b, c || d]", 3, 1},
		{"object entries", "({left: a && b, right: c || d})", 3, 1},
		{"index", "tab[a && b] = c || d", 3, 1},
		{"interpolation", "`\u0024{a && b} \u0024{c || d}`", 3, 1},
		{"sequence", "(a && b, c || d)", 3, 1},
		{"logical assignment", "(a &&= b || c)", 3, 1},
		{"nullish assignment", "(a ??= b || c)", 3, 1},
		{"single grouped expression", "(a && b) && (c || d)", 4, 3},
		{"literal punctuation", "'a && b || c'", 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &review.SourceSnapshot{Content: "function run(a, b, c, d) { return " + tc.expression + "; }\n"}
			result, err := parseJavaScriptMetrics(t.Context(), source, ".js")
			if err != nil || !result.complete || len(result.functions) != 1 {
				t.Fatalf("unexpected expression result: %+v, %v", result, err)
			}
			function := result.functions[0]
			assertWebFunction(t, function, "", "run", "", function.position, 1, 4, tc.complexity, 0, tc.operators)
		})
	}
}

func TestStaticWebClassFieldEvaluation(t *testing.T) {
	for _, dialect := range []struct {
		suffix string
		parse  func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error)
	}{
		{".js", parseJavaScriptMetrics},
		{".ts", parseTypeScriptMetrics},
	} {
		for _, tc := range []struct {
			name, field           string
			complexity, operators int
		}{
			{"instance", "field = a && b && c;", 1, 0},
			{"private instance", "#field = a && b && c;", 1, 0},
			{"computed instance", "[a && b] = a && b && c;", 2, 1},
			{"field named static", "static = a && b && c;", 1, 0},
			{"static initializer", "static field = a && b && c;", 3, 2},
			{"separate static initializers", "static left = a && b; static right = b && c;", 3, 1},
			{"computed name", "[a && b && c] = 1;", 3, 2},
		} {
			t.Run(dialect.suffix+"/"+tc.name, func(t *testing.T) {
				source := &review.SourceSnapshot{Content: "function wrapper(a, b, c) { class Nested { " + tc.field + " } return Nested; }"}
				metrics, err := dialect.parse(t.Context(), source, dialect.suffix)
				if err != nil || !metrics.complete || len(metrics.functions) != 1 {
					t.Fatalf("unexpected field measurement: %+v, %v", metrics, err)
				}
				function := metrics.functions[0]
				assertWebFunction(t, function, "", "wrapper", "", function.position, 1, 3, tc.complexity, 0, tc.operators)
			})
		}
	}
}

func TestStaticJavaScriptElseIfAndNestedArrows(t *testing.T) {
	source := &review.SourceSnapshot{Content: `const select = x => y => x && y;
function choose(x) {
  if (x === 1) return 1;
  else if (x === 2) return 2;
  else if (x === 3) return 3;
  else return 4;
}
`}
	metrics, err := parseJavaScriptMetrics(t.Context(), source, ".mjs")
	if err != nil || !metrics.complete || len(metrics.functions) != 3 {
		t.Fatalf("unexpected nested arrow result: %+v, %v", metrics, err)
	}
	assertWebFunction(t, metrics.functions[0], "", "select", "", Range{1, 16, 1, 32}, 1, 1, 1, 0, 0)
	assertWebFunction(t, metrics.functions[1], "", "arrow function", "select", Range{1, 21, 1, 32}, 1, 1, 2, 0, 1)
	assertWebFunction(t, metrics.functions[2], "", "choose", "", Range{2, 1, 7, 2}, 6, 1, 4, 1, 0)
	if metrics.functions[0].closure || !metrics.functions[1].closure {
		t.Fatalf("unexpected arrow identities: %+v", metrics.functions[:2])
	}
}

func TestStaticJavaScriptStructure(t *testing.T) {
	source := &review.SourceSnapshot{Content: `function nested(a, b, c) {
  if (a) { if (b) { if (c) return 1; } }
}
function flat(a, b, c) {
  if (!a) return;
  if (!b) return;
  if (!c) return;
}
function choices(a, b, c, d) {
  if (a) return;
  else if (b) return;
  else {
    try { send(a && b, c && d); }
    catch ({ reason }) { return a ? reason : c; }
  }
  return (a && b) || (c && d);
}
function structure(list, target) {
  var a;
  var a;
  var target;
  const { name: alias, ...rest } = target;
  let [first = seed(), , ...others] = list;
  for (let { id, value: [x, y] } of list) {
    for (target of list) { let a; use(a); }
  }
  for (const key in target) use(key);
  switch (a) {
    case 0:
    case 1: target?.one?.().field[two().three()].four(another().branch()).five(); break;
    case 2: target.other();
    case 3:
    default: new Box().get().map(help().side()).close();
  }
}
`}
	metrics, err := parseJavaScriptMetrics(t.Context(), source, ".mjs")
	if err != nil || !metrics.complete || len(metrics.functions) != 4 {
		t.Fatalf("unexpected JavaScript structure: %+v, %v", metrics, err)
	}
	assertWebStructure(t, metrics.functions[0], 6, 0, 0, 0, 0)
	assertWebStructure(t, metrics.functions[1], 3, 0, 0, 0, 0)
	assertWebStructure(t, metrics.functions[2], 13, 0, 1, 0, 1)
	assertWebStructure(t, metrics.functions[3], 5, 2, 10, 3, 4)
}

func TestStaticJavaScriptCognitiveLogicalGroups(t *testing.T) {
	for _, tc := range []struct {
		expression         string
		cognitive, boolean int
	}{
		{"(a && b) === (c && d)", 2, 2},
		{"a && (b && c)", 1, 2},
		{"a && (b || c) && d", 3, 3},
		{"(a && b) === (c && d) && a", 3, 3},
		{"check(a && b, c && d)", 2, 1},
	} {
		t.Run(tc.expression, func(t *testing.T) {
			source := &review.SourceSnapshot{Content: "function run(a, b, c, d) { return " + tc.expression + "; }"}
			metrics, err := parseJavaScriptMetrics(t.Context(), source, ".js")
			if err != nil || !metrics.complete || len(metrics.functions) != 1 {
				t.Fatalf("unexpected logical groups: %+v, %v", metrics, err)
			}
			values := metrics.functions[0].values
			if values[MaxCognitiveComplexity] != tc.cognitive || values[MaxBooleanOperators] != tc.boolean {
				t.Fatalf("unexpected cognitive or Boolean value: %+v", values)
			}
		})
	}
}

func TestStaticWebStructureDelta(t *testing.T) {
	const before = `
  let x = input;
  if (input) return x;
  for (const item of input) { use(item); }
  switch (x) { case 1: break; default: break; }
  return target.first().next();
`
	const after = `
  let x = input, y = target;
  if (input) { if (target) use(input); }
  for (const item of input) { while (target) { use(item); break; } }
  switch (x) { case 1: break; case 2: break; default: break; }
  return target.first().next().done();
`
	type values struct{ base, head int }
	want := map[RuleID]values{MaxCognitiveComplexity: {3, 7}, MaxNestedLoops: {1, 2}, MaxLocalVariables: {2, 3},
		MaxSwitchCases: {2, 3}, MaxCallChainLength: {2, 3}}
	for _, dialect := range []struct {
		filename, parameters string
		language             Language
	}{
		{"sample.mjs", "input, target", JavaScript},
		{"sample.tsx", "input: Item[], target: Handler", TypeScript},
	} {
		t.Run(dialect.filename, func(t *testing.T) {
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			write := func(body string) {
				t.Helper()
				source := "function run(" + dialect.parameters + ") {" + body + "}\n\n" +
					"function stable(" + dialect.parameters + ") {" + after + "}\n"
				writeFixtureSource(t, filepath.Join(repo, dialect.filename), source)
			}
			write(before)
			base := commitFixture(t, repo, "before")
			write(after)
			head := commitFixture(t, repo, "after")
			snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
			if err != nil {
				t.Fatal(err)
			}
			selection, err := Select(t.Context(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			policy := DefaultPolicy()
			for id, setting := range policy.Rules[dialect.language] {
				limits, enabled := want[id]
				setting.Enabled = enabled
				if enabled {
					setting.Threshold = limits.base
				}
				policy.Rules[dialect.language][id] = setting
			}
			result, err := selection.Analyze(t.Context(), policy)
			if err != nil || result.Status != Complete || len(result.Findings) != len(want) {
				t.Fatalf("want five findings with complete coverage: %+v, %v", result, err)
			}
			for _, finding := range result.Findings {
				limits, ok := want[finding.RuleID]
				if !ok || finding.Symbol != "run" || finding.Base == nil || *finding.Base != limits.base ||
					finding.Head == nil || *finding.Head != limits.head || finding.Delta == nil || *finding.Delta != limits.head-limits.base {
					t.Fatalf("unexpected structure delta: %+v", finding)
				}
			}
			for id, limits := range want {
				setting := policy.Rule(dialect.language, id)
				setting.Threshold = limits.head
				policy.Rules[dialect.language][id] = setting
			}
			result, err = selection.Analyze(t.Context(), policy)
			if err != nil || result.Status != Complete || len(result.Findings) != 0 {
				t.Fatalf("reaching a threshold must not report a finding: %+v, %v", result, err)
			}
		})
	}
}

func TestStaticJavaScriptFunctionBindings(t *testing.T) {
	source := &review.SourceSnapshot{Content: `const run = input => {
  var inp\u{75}t;
  var a;
  for (var a of input) {}
  var \u0061;
  var helper;
  function helper() { let local; }
  class Box { static { var a; var a; } }
  { let a; const { [a()]: alias = fallback(), shorthand = 1 } = input; }
};
`}
	metrics, err := parseJavaScriptMetrics(t.Context(), source, ".js")
	if err != nil || !metrics.complete || len(metrics.functions) != 2 {
		t.Fatalf("unexpected JavaScript function bindings: %+v, %v", metrics, err)
	}
	assertWebStructure(t, metrics.functions[0], 1, 1, 5, 0, 1)
	assertWebStructure(t, metrics.functions[1], 0, 0, 1, 0, 0)
}

func TestStaticJavaScriptSwitchBodyGroups(t *testing.T) {
	source := &review.SourceSnapshot{Content: `function select(x, y) {
  switch (x) { case 0: case 1: ; default: run(); }
  switch (y) {
    case 1: run();
    case 2: break;
    default: return 0;
  }
}
`}
	metrics, err := parseJavaScriptMetrics(t.Context(), source, ".js")
	if err != nil || !metrics.complete || len(metrics.functions) != 1 {
		t.Fatalf("unexpected switch measurement: %+v, %v", metrics, err)
	}
	assertWebStructure(t, metrics.functions[0], 2, 0, 0, 3, 1)
}

func assertWebStructure(t *testing.T, function functionMetrics, cognitive, loops, locals, cases, chain int) {
	t.Helper()
	for id, want := range map[RuleID]int{
		MaxCognitiveComplexity: cognitive, MaxNestedLoops: loops, MaxLocalVariables: locals,
		MaxSwitchCases: cases, MaxCallChainLength: chain,
	} {
		if got, available := function.values[id]; !available || got != want {
			t.Errorf("%s: %s = %d (available %t), want %d", function.name, id, got, available, want)
		}
	}
}

func TestStaticJavaScriptMoveAndMalformedCoverage(t *testing.T) {
	const method = "export function read(a, b) { return a || b; }\n"
	moved := webMetricFiles(t, JavaScript, map[string]string{
		"source.js":       method + "console.log('source');\n",
		"destination.mjs": "console.log('destination');\n",
	}, map[string]string{
		"source.js":       "console.log('source');\n",
		"destination.mjs": "console.log('destination');\n// moved\n" + method,
	})
	if moved.Status != Complete || len(moved.Findings) != 0 {
		t.Fatalf("moving an existing implementation changed its measurements: %+v", moved.Findings)
	}
	broken := webMetricDelta(t, "sample.jsx", JavaScript, "const good = 0;\n", "const broken = ;  \n")
	if broken.Status != Partial || len(broken.Findings) != 1 || broken.Findings[0].RuleID != TrailingWhitespace ||
		len(broken.Coverage) != 1 || broken.Coverage[0].Reason == "" {
		t.Fatalf("broken JavaScript lost the available formatting result: %+v", broken)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := parseJavaScriptMetrics(ctx, &review.SourceSnapshot{Content: method}, ".js"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected a canceled JavaScript analysis, got %v", err)
	}
}

func assertWebFunction(t *testing.T, function functionMetrics, owner, name, parent string, position Range, lines, parameters, complexity, nesting, operators int) {
	t.Helper()
	want := map[RuleID]int{MaxFunctionLines: lines, MaxParameters: parameters, MaxCyclomaticComplexity: complexity, MaxNestingDepth: nesting, MaxBooleanOperators: operators}
	if function.owner != owner || function.name != name || function.parent != parent || function.position != position ||
		function.signature == "" || function.fingerprint == "" {
		t.Fatalf("got %+v, want %s.%s within %q at %+v with metrics %+v", function, owner, name, parent, position, want)
	}
	for id, value := range want {
		if got, available := function.values[id]; !available || got != value {
			t.Errorf("%s: %s = %d (available %t), want %d", name, id, got, available, value)
		}
	}
}
