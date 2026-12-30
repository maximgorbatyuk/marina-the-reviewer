package staticanalysis

import "testing"

func TestStaticWebBranchOccurrences(t *testing.T) {
	const before = `function run(a, b, n, next) {
  if (a) handle(1);
  else if (b) handle(2);
  else if (a) handle(3);
}
`
	const after = `function run(a, b, n, next) {
  if (a) handle(1);
  else if (b) handle(2);
  else if (b) handle(3);
  if (a === true) { handle("one"); }
  else if (b) { handle(/* Same argument. */ "one"); }
  if (a) { /* Intentionally empty. */ }
  if (b) handle(4); else ;
  try { handle(5); } catch { /* Only a comment. */ }
  switch (n) {
    case 1:
    case 2: handle(6); break;
    case 3: handle(6); break;
    case 4: handle("handle(6)"); break;
  }
  return (a ? 1 : 2)
    ? (b ? 3 : 4)
    : () => n ? 5 : 6;
}
`
	for _, dialect := range []struct {
		name     string
		language Language
	}{{"sample.mjs", JavaScript}, {"sample.tsx", TypeScript}} {
		t.Run(dialect.name, func(t *testing.T) {
			result := webMetricDelta(t, dialect.name, dialect.language, before, after)
			if result.Status != Complete {
				t.Fatalf("branch coverage %s, want complete: %+v", result.Status, result.Coverage)
			}
			assertWebBranchRules(t, result,
				webBranchExpectation{DuplicateConditions, 4, 3},
				webBranchExpectation{IdenticalBranches, 6, 5},
				webBranchExpectation{EmptyConditionalBlock, 7, 0},
				webBranchExpectation{EmptyConditionalBlock, 8, 0},
				webBranchExpectation{EmptyCatch, 9, 0},
				webBranchExpectation{DuplicateSwitchCases, 13, 12},
				webBranchExpectation{NestedTernaryOperator, 16, 16},
				webBranchExpectation{NestedTernaryOperator, 17, 16},
			)
		})
	}
}

func TestStaticWebBranchSafety(t *testing.T) {
	const before = `function run(a, b, n, next, object) {
  return a;
}
`
	const after = `function run(a, b, n, next, object) {
  if (next()) handle(1);
  else if (next()) handle(2);
  if (object.ready) handle(3);
  else if (object.ready) handle(4);
  if (unknown) handle(5);
  else if (unknown) handle(6);
  if (a == true) handle(7);
  else if (a == true) handle(8);
  if (a) handle(9);
  else if (next()) handle(10);
  else if (a) handle(11);
  if (a && b) handle(12);
  else if (a && b) handle(13);
  if (a === true) handle(14);
  else if (a === true) handle(15);
  const local = Boolean(a);
  if (local) handle(18);
  else if (local) handle(19);
  if (a) handle("value  one");
  else handle("value one");
  switch (n) {
    case 1: handle(16);
    case 2: handle(16);
    case 3:
    case 4: handle(17); break;
  }
  return a ? () => b ? 1 : 2 : <Pane title="x ? y : z" />;
}
function asi(a, value) {
  if (a) {
    return
    value;
  } else {
    return value;
  }
}
`
	result := webMetricDelta(t, "sample.tsx", TypeScript, before, after)
	assertWebBranchRules(t, result,
		webBranchExpectation{DuplicateConditions, 14, 13},
		webBranchExpectation{DuplicateConditions, 16, 15},
		webBranchExpectation{DuplicateConditions, 19, 18},
	)
	for _, file := range result.Coverage {
		for _, rule := range file.Rules {
			if rule.RuleID == DuplicateConditions && rule.Reason == "condition_stability_unproven" {
				return
			}
		}
	}
	t.Errorf("want a coverage limit for unproven condition stability: %+v", result.Coverage)
}

func TestStaticWebBranchWithLookup(t *testing.T) {
	const before = "function run(a, scope) { return a; }\n"
	const after = `function run(a, scope) {
  with (scope) {
    if (a) handle(1);
    else if (a) handle(2);
  }
  if (a) handle(3);
  else if (a) handle(4);
}
`
	result := webMetricDelta(t, "sample.cjs", JavaScript, before, after)
	assertWebBranchRules(t, result, webBranchExpectation{DuplicateConditions, 7, 6})
}

type webBranchExpectation struct {
	rule          RuleID
	line, related int
}

func assertWebBranchRules(t *testing.T, result Result, expected ...webBranchExpectation) {
	t.Helper()
	want := make(map[webBranchExpectation]bool, len(expected))
	for _, expectation := range expected {
		want[expectation] = true
	}
	for _, finding := range result.Findings {
		switch finding.RuleID {
		case DuplicateConditions, IdenticalBranches, DuplicateSwitchCases, EmptyCatch, EmptyConditionalBlock, NestedTernaryOperator:
			got := webBranchExpectation{rule: finding.RuleID, line: finding.Range.StartLine}
			if len(finding.Related) == 1 && finding.Related[0].Path == finding.Path {
				got.related = finding.Related[0].Range.StartLine
			} else if len(finding.Related) != 0 {
				t.Errorf("invalid related location: %+v", finding)
			}
			if !want[got] || finding.Symbol != "run" || finding.SymbolRange == nil || finding.SymbolRange.StartLine != 1 {
				t.Errorf("unexpected branch finding: %+v", finding)
			}
			delete(want, got)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing branch findings %v", want)
	}
}

func TestStaticWebTernaryOccurrenceDelta(t *testing.T) {
	const before = `function run(a, b) {
  const stable = (a ? 1 : 2) ? 3 : 4;
  const moved = a ? (b ? 1 : 2) : 3;
  try { call(1); } catch (error) {}
  try { call(2); } catch (error) { throw error; }
  return [stable, moved];
}
`
	const after = `function run(a, b) {
  const stable = (a ? 1 : 9) ? 3 : 4;
  const moved = a ? 3 : (b ? 1 : 2);
  try { call(1); } catch (error) { throw error; }
  try { call(2); } catch (error) {}
  return [stable, moved];
}
`
	for _, dialect := range []struct {
		name     string
		language Language
	}{{"sample.mjs", JavaScript}, {"sample.tsx", TypeScript}} {
		t.Run(dialect.name, func(t *testing.T) {
			result := webMetricDelta(t, dialect.name, dialect.language, before, after)
			assertWebBranchRules(t, result, webBranchExpectation{NestedTernaryOperator, 3, 3}, webBranchExpectation{EmptyCatch, 5, 0})
		})
	}
}

func TestWebBranchesOutsideFunctions(t *testing.T) {
	for _, suffix := range []string{".js", ".mjs", ".cjs", ".jsx", ".ts", ".mts", ".cts", ".tsx"} {
		t.Run(suffix, func(t *testing.T) {
			path := "sample" + suffix
			const source = "try { work(); } catch {}\nclass X {\n static { if (true) {} }\n field = true ? false ? 1 : 2 : 3;\n method = () => { if (true) {} };\n}\n"
			result := pinnedStructuralResult(t, nil, map[string]string{path: source}, DefaultPolicy())
			want := map[RuleID]int{EmptyCatch: 1, EmptyConditionalBlock: 2, NestedTernaryOperator: 1}
			assertOutsideBranches(t, result, want)
			result = pinnedStructuralResult(t, map[string]string{path: source}, map[string]string{path: "\n" + source}, DefaultPolicy())
			assertOutsideBranches(t, result, nil)
		})
	}
}

func assertOutsideBranches(t *testing.T, result Result, want map[RuleID]int) {
	t.Helper()
	counts := map[RuleID]int{}
	for _, f := range result.Findings {
		for _, id := range branchRuleIDs() {
			if id == f.RuleID {
				counts[id]++
				if f.Range.StartLine <= 0 || f.Range.StartColumn <= 0 {
					t.Errorf("invalid finding range: %+v", f)
				}
			}
		}
	}
	for id, count := range counts {
		if count != want[id] {
			t.Errorf("%s: got %d, want %d", id, count, want[id])
		}
	}
	for id, count := range want {
		if counts[id] != count {
			t.Errorf("%s: got %d, want %d", id, counts[id], count)
		}
	}
}
