package staticanalysis

import "testing"

func TestGoEditedCallbackTargets(t *testing.T) {
	for _, test := range []struct{ name, old, next string }{
		{
			"assigned function",
			"walk = func(a,b,c bool) bool { return a && b && c }",
			"walk = func(a,b,c,d bool) bool { return a && b && c && d }",
		},
		{
			"distinct assignments",
			"first = find(1, func() bool { return a && b && c })\nlast = find(2, func() bool { return a && b && c && d })",
			"last = find(3, func() bool { return a && b })\nfirst = find(4, func() bool { return a && b && c && d })",
		},
		{
			"single call site",
			"wrap(1, func() bool { return a && b && c })",
			"wrap(1, func() bool { return a && b && c && d })",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := goCallbackComparison(t, test.old, test.next)
			findings := matcherBooleanFindings(result)
			if result.Status != Complete || len(findings) != 1 {
				t.Fatalf("got %s with %d findings", result.Status, len(findings))
			}
			assertTextMetric(t, findings[0].Base, 2)
			assertTextMetric(t, findings[0].Head, 3)
		})
	}
}

func TestGoIdenticalCallbacksOnSurvivingLines(t *testing.T) {
	const body = "run(func(){ work() })\nrun(func(){ work() })"
	result := goCallbackComparison(t, body, "update()\n"+body)
	if result.Status != Complete || len(result.Findings) != 0 {
		t.Fatalf("got %s and %d findings", result.Status, len(result.Findings))
	}
}

func TestGoNestedAssignmentPreservesUnchangedCallback(t *testing.T) {
	const old = "walk := func() bool { return true && true && true && true }\n_ = walk()"
	const next = "retain := func() bool { return true && true && true && true }\n_ = retain()\n{\n" +
		"walk := func() bool { return true && true && true }\n_ = walk()\n}"
	result := goCallbackComparison(t, old, next)
	findings := matcherBooleanFindings(result)
	if result.Status != Complete || len(findings) != 1 || findings[0].Range.StartLine != 6 || findings[0].Base != nil {
		t.Fatalf("want the new callback finding on line 6, got %s %+v", result.Status, findings)
	}
	assertTextMetric(t, findings[0].Head, 2)
}

func TestGoMovedFunctionKeepsDistinctAssignedCallbacks(t *testing.T) {
	const old = "package sample\nfunc stays() {}\nfunc runAll() {\n" +
		"start = find(oldLimit(), func() bool { return a && b && c })\n" +
		"end = find(oldLimit(), func() bool { return a && b })\n}\n"
	const next = "package sample\nfunc runAll() {\n" +
		"start = find(newLimit(), func() bool { return a && b && c && d })\n" +
		"end = find(newLimit(), func() bool { return a && d })\n}\n"
	result := compareMatcherFixture(t, Go, map[string]string{"sites.go": old},
		map[string]string{"sites.go": "package sample\nfunc stays() {}\n", "moved.go": next})
	findings := matcherBooleanFindings(result)
	if result.Status != Complete || len(findings) != 1 || findings[0].Path != "moved.go" {
		t.Fatalf("want one finding in the moved function, got %s %+v", result.Status, findings)
	}
	assertTextMetric(t, findings[0].Base, 2)
	assertTextMetric(t, findings[0].Head, 3)
}

func goCallbackComparison(t *testing.T, before, after string) Result {
	t.Helper()
	files := func(body string) map[string]string {
		return map[string]string{"sites.go": "package sample\nfunc runAll() {\n" + body + "\n}\n"}
	}
	return compareMatcherFixture(t, Go, files(before), files(after))
}

func TestGoSeparateConditionalBindings(t *testing.T) {
	for _, test := range []struct {
		name, first, next string
		want              Status
	}{
		{"different tests", "_, ok := lookup(1); ok", "_, ok := lookup(2); ok", Complete},
		{"same call", "_, ok := lookup(1); ok", "_, ok := lookup(1); ok", Partial},
		{"different result slots", "_, ok := lookup(1); ok", "ok, _ := lookup(1); ok", Complete},
		{"different initializer expressions", "_, ok := a(), b(); ok", "_, ok := a(), c(); ok", Complete},
		{"inherited binding", "_, ok := lookup(1); ok", "ok", Partial},
		{"unrelated initializer", "a := other(); test()", "b := second(); test()", Partial},
	} {
		t.Run(test.name, func(t *testing.T) {
			src := "package sample\nfunc f(){ if " + test.first + " { left() } else if " + test.next + " { right() } }\n"
			r := pinnedStructuralResult(t, nil, map[string]string{"check.go": src}, goEvidencePolicy(DuplicateConditions))
			if r.Status != test.want || len(r.Findings) != 0 {
				t.Fatalf("got %s, findings %d, want %s", r.Status, len(r.Findings), test.want)
			}
		})
	}
}

func TestGoBranchBodiesSurviveInitializerChanges(t *testing.T) {
	for _, test := range []struct {
		rule RuleID
		body string
	}{
		{IdenticalBranches, "{ work() } else if _, ok := lookup(2); ok { work() }"},
		{EmptyConditionalBlock, "{}"},
	} {
		t.Run(string(test.rule), func(t *testing.T) {
			const start = "package sample\nfunc runAll() {\nif _, ok := lookup("
			old := start + "1); ok " + test.body + "\n}\n"
			next := start + "3); ok " + test.body + "\n}\n"
			result := pinnedStructuralResult(t, map[string]string{"site.go": old}, map[string]string{"site.go": next},
				goEvidencePolicy(test.rule))
			if result.Status != Complete || len(result.Findings) != 0 {
				t.Fatalf("want complete with no new branch findings, got %s %+v", result.Status, result.Findings)
			}
		})
	}
}
