package staticanalysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func compareMatcherFixture(t *testing.T, language Language, baseFiles, headFiles map[string]string) Result {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	for path, source := range baseFiles {
		writeFixtureSource(t, filepath.Join(repo, path), source)
	}
	base := commitFixture(t, repo, "base")
	for path := range baseFiles {
		if _, exists := headFiles[path]; !exists {
			if err := os.Remove(filepath.Join(repo, path)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for path, source := range headFiles {
		writeFixtureSource(t, filepath.Join(repo, path), source)
	}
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
	for _, id := range RuleIDs() {
		setting := policy.Rule(language, id)
		setting.Enabled = false
		policy.Rules[language][id] = setting
	}
	policy.Rules[language][MaxBooleanOperators] = RuleSettings{Enabled: true, Severity: Warning, Threshold: 1}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func matcherBooleanFindings(result Result) []Finding {
	var findings []Finding
	for _, finding := range result.Findings {
		if finding.RuleID == MaxBooleanOperators {
			findings = append(findings, finding)
		}
	}
	return findings
}

func TestStaticMatcherReorderedCallbacks(t *testing.T) {
	base := "function bind(a, b, c) {\n  send(() => a && b && c);\n  send(() => a);\n  send(() => b);\n}\n"
	head := "function bind(a, b, c) {\n  emit(() => a);\n  emit(() => a && b && c);\n  emit(() => c);\n}\n"
	r := compareMatcherFixture(t, JavaScript, map[string]string{"callbacks.js": base}, map[string]string{"callbacks.js": head})
	if findings := matcherBooleanFindings(r); len(findings) != 0 || r.Status != Complete {
		t.Fatalf("reordered lambdas = %v, status = %s", findings, r.Status)
	}
}

func TestStaticMatcherCopyFromEditedCallback(t *testing.T) {
	base := "function bind(a, b, c, d) {\n  sendFirst(() => a && b && c && d);\n}\n"
	head := "function bind(a, b, c, d) {\n  sendFirst(() => a && b && c);\n  sendCopy(() => a && b && c && d);\n}\n"
	r := compareMatcherFixture(t, JavaScript, map[string]string{"callbacks.js": base}, map[string]string{"callbacks.js": head})
	findings := matcherBooleanFindings(r)
	if len(findings) != 1 || findings[0].Range.StartLine != 3 || findings[0].Base != nil || findings[0].Head == nil || *findings[0].Head != 3 || r.Status != Complete {
		t.Fatalf("only the newly copied callback should be reported, got %v, status = %s", findings, r.Status)
	}
}

func TestStaticMatcherJestFactoriesAndScenarios(t *testing.T) {
	const base = `jest.mock("first", () => globalThis.a && globalThis.b && globalThis.c);
jest.mock("second", () => globalThis.a && globalThis.b && globalThis.c);
describe("feature", () => {
    it("first case", () => globalThis.a && globalThis.b && globalThis.c);
    it("second case", () => globalThis.a && globalThis.b && globalThis.c);
});
`
	const head = `jest.mock("second", () => globalThis.a && globalThis.b && globalThis.c && globalThis.d);
jest.mock("first", () => globalThis.a);
describe("feature", () => {
    it("second case", () => globalThis.a);
    it("first case", () => globalThis.a && globalThis.b && globalThis.c && globalThis.d);
});
`
	result := compareMatcherFixture(t, JavaScript, map[string]string{"feature.test.js": base}, map[string]string{"feature.test.js": head})
	findings := matcherBooleanFindings(result)
	if result.Status != Complete || len(findings) != 2 {
		t.Fatalf("expected two attributable increases, got %s %+v", result.Status, findings)
	}
	for _, finding := range findings {
		if finding.Base == nil || *finding.Base != 2 || finding.Head == nil || *finding.Head != 3 {
			t.Fatalf("unexpected comparison: %+v", finding)
		}
	}
}

func TestStaticMatcherJavaOverloadBodyTransfer(t *testing.T) {
	const base = `class Example {
    int sanitize(String text) {
        prepare(text);
        return replaceMatches(text, (a, b, c, d) -> a && b && c);
    }
}
`
	const head = `class Example {
    int sanitize(String text) {
        return sanitize(text, 5);
    }

    int sanitize(String text, int size) {
        prepare(text);
        return replaceMatches(text, (a, b, c, d) -> a && b && c && size > 1);
    }
}
`
	result := compareMatcherFixture(t, Java, map[string]string{"Example.java": base}, map[string]string{"Example.java": head})
	findings := matcherBooleanFindings(result)
	if result.Status != Complete || len(findings) != 1 || findings[0].Base == nil || *findings[0].Base != 2 ||
		findings[0].Head == nil || *findings[0].Head != 3 {
		t.Fatalf("want the verified callback increase after transfer: %s %+v", result.Status, findings)
	}
	other := strings.Replace(head, "return sanitize(text, 5);", "return unrelated(text, 5);", 1)
	result = compareMatcherFixture(t, Java, map[string]string{"Example.java": base}, map[string]string{"Example.java": other})
	if result.Status != Partial || len(matcherBooleanFindings(result)) != 0 {
		t.Fatalf("an unrelated wrapper cannot prove transfer: %s %+v", result.Status, result.Findings)
	}
}

func TestStaticMatcherCompetingJestFactoriesRetainIndependentFinding(t *testing.T) {
	const before = `jest.mock("repeat", () => globalThis.a);
jest.mock("repeat", () => globalThis.b);
function independent(a, b, c) { return a && b; }
`
	const after = `jest.mock("repeat", () => globalThis.b);
jest.mock("repeat", () => globalThis.a && globalThis.b && globalThis.c);
function independent(a, b, c) { return a && b && c; }
`
	result := compareMatcherFixture(t, JavaScript, map[string]string{"feature.test.js": before}, map[string]string{"feature.test.js": after})
	findings := matcherBooleanFindings(result)
	if result.Status != Partial || len(findings) != 1 || findings[0].Symbol != "independent" {
		t.Fatalf("competing callback sites hid a proven function comparison: %s %+v", result.Status, findings)
	}
	for _, rule := range result.Coverage[0].Rules {
		if rule.RuleID == MaxBooleanOperators && (rule.Status != "violation" || len(rule.Limitations) != 1 ||
			rule.Limitations[0].Line != 2) {
			t.Fatalf("missing callback limitation on a proven violation: %+v", rule)
		}
	}
}

func TestStaticMatcherLimitsConflictingCallbackPositions(t *testing.T) {
	base := "function bind(a, b, c) {\n  send(() => a && b && c);\n  send(() => a);\n  send(() => b);\n}\n"
	head := "function bind(a, b, c) {\n  emit(() => a);\n  emit(() => c);\n  emit(() => a && b && c);\n}\n"
	r := compareMatcherFixture(t, JavaScript, map[string]string{"callbacks.js": base}, map[string]string{"callbacks.js": head})
	if findings := matcherBooleanFindings(r); len(findings) != 0 || r.Status != Partial || len(r.Coverage) != 1 || r.Coverage[0].Reason != "javascript_symbol_comparison_limited" {
		t.Fatalf("conflicting callback positions = %v, status = %s", findings, r.Status)
	}
}

func TestStaticMatcherJavaCrossOwner(t *testing.T) {
	const body = "  static boolean ready(boolean a, boolean b, boolean c) { return a && b && c; }\n"
	const baseA = "class Source {\n  int marker = 1;\n" + body + "}\n"
	const newB = "class Target {\n" + body + "}\n"
	for _, tc := range []struct {
		name       string
		base, head map[string]string
		want       int
		status     Status
	}{
		{"moved", map[string]string{"Source.java": baseA}, map[string]string{"Source.java": "class Source {\n  int marker = 1;\n}\n", "Target.java": newB}, 0, Complete},
		{"copied", map[string]string{"Source.java": baseA}, map[string]string{"Source.java": "class Source {\n  int marker = 2;\n" + body + "}\n", "Target.java": newB}, 1, Complete},
		{"ambiguous origins", map[string]string{"Source.java": baseA, "Second.java": "class Second {\n  int marker = 1;\n" + body + "}\n"}, map[string]string{"Source.java": "class Source {\n  int marker = 1;\n}\n", "Second.java": "class Second {\n  int marker = 1;\n}\n", "Target.java": newB}, 0, Partial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := compareMatcherFixture(t, Java, tc.base, tc.head)
			findings := matcherBooleanFindings(r)
			if len(findings) != tc.want || r.Status != tc.status {
				t.Fatalf("cross-owner result = %v, status = %s, want %d findings and %s", findings, r.Status, tc.want, tc.status)
			}
			if len(findings) > 0 && (findings[0].Path != "Target.java" || findings[0].Base != nil) {
				t.Fatalf("the copy should be a new finding at its destination: %v", findings)
			}
		})
	}
}

func TestStaticMatcherLambdaAfterEnclosingSignatureEdit(t *testing.T) {
	for _, tc := range []struct {
		language            Language
		path, before, after string
	}{
		{Java, "Logic.java", "class Logic {\n  void run(boolean a, boolean b, boolean c, boolean d) {\n    java.util.function.BooleanSupplier value = () -> a && b && c && d;\n  }\n}\n", "class Logic {\n  void run(boolean a, boolean b, boolean c, boolean d, int count) {\n    java.util.function.BooleanSupplier value = () -> a && b && c;\n  }\n}\n"},
		{CSharp, "Logic.cs", "class Logic {\n  void Run(bool a, bool b, bool c, bool d) {\n    System.Func<bool> value = () => a && b && c && d;\n  }\n}\n", "class Logic {\n  void Run(bool a, bool b, bool c, bool d, int count) {\n    System.Func<bool> value = () => a && b && c;\n  }\n}\n"},
	} {
		t.Run(string(tc.language), func(t *testing.T) {
			for _, scenario := range []struct {
				name, after, reason string
				status              Status
			}{
				{"signature unchanged", strings.Replace(tc.after, ", int count", "", 1), "", Complete},
				{"signature edited", tc.after, string(tc.language) + "_symbol_comparison_limited", Partial},
				{"signature edited across lines", strings.Replace(tc.after, ", int count) {", ",\n      int count\n  ) {", 1), string(tc.language) + "_symbol_comparison_limited", Partial},
			} {
				t.Run(scenario.name, func(t *testing.T) {
					r := compareMatcherFixture(t, tc.language, map[string]string{tc.path: tc.before}, map[string]string{tc.path: scenario.after})
					if findings := matcherBooleanFindings(r); len(findings) != 0 || r.Status != scenario.status || len(r.Coverage) != 1 || r.Coverage[0].Reason != scenario.reason {
						t.Fatalf("improved lambda = %v, status = %s, coverage = %v", findings, r.Status, r.Coverage)
					}
				})
			}
		})
	}
}

func TestStaticMatcherLambdaWithMisleadingProjectedLine(t *testing.T) {
	const path = "Container.cs"
	const base = `class Container {
  void Review(bool a, bool b, bool c, bool d) {
    System.Func<bool> choose = () => a && b && c && d;
    var first = a;
    var second = b;
    var third = c;
    var fourth = d;
  }
}
`
	const head = `class Container {
  void Review(bool a, bool b,
    bool c, bool d,
    int version) {
    System.Func<bool> choose = () => a && b && c;
    var first = b;
    var second = c;
    var third = d;
    var fourth = a;
  }
}
`
	report := compareMatcherFixture(t, CSharp, map[string]string{path: base}, map[string]string{path: head})
	findings := matcherBooleanFindings(report)
	if report.Status != Partial || len(findings) != 0 || len(report.Coverage) != 1 || report.Coverage[0].Reason != "csharp_symbol_comparison_limited" {
		t.Fatalf("improved closure in an edited declaration: status=%s, findings=%v, coverage=%v", report.Status, findings, report.Coverage)
	}
}

func TestStaticMatcherNewLambdaInExpandedEnclosingDeclaration(t *testing.T) {
	const path = "Logic.cs"
	const head = `class Logic {
  void Run(
    bool a, bool b, bool c, bool d,
    int count) {
    System.Func<bool> added = () => a && b && c;
    System.Func<bool> retained = () => a && b && c && d;
  }
  void Other(bool a, bool b, bool c, bool d) {
    var value = a;
  }
}
`
	for _, tc := range []struct {
		name, run, other string
	}{
		{"retained closure consumed", "System.Func<bool> retained = () => a && b && c && d;", "var value = a;"},
		{"unmatched closure in adjacent method", "var value = a;", "System.Func<bool> removed = () => a || b || c || d;"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := "class Logic {\n  void Run(bool a, bool b, bool c, bool d) {\n    " + tc.run + "\n  }\n" +
				"  void Other(bool a, bool b, bool c, bool d) {\n    " + tc.other + "\n  }\n}\n"
			after := head
			if tc.name == "unmatched closure in adjacent method" {
				after = strings.Replace(after, "    System.Func<bool> retained = () => a && b && c && d;\n", "", 1)
			}
			r := compareMatcherFixture(t, CSharp, map[string]string{path: base}, map[string]string{path: after})
			findings := matcherBooleanFindings(r)
			if len(findings) != 1 || findings[0].Base != nil || findings[0].Head == nil || *findings[0].Head != 2 || r.Status != Complete {
				t.Fatalf("only the new callback should be reported, got %v, status = %s", findings, r.Status)
			}
		})
	}
}

const (
	goMatcherPrior = "prior.go"
	goMatcherMoved = "moved.go"
)

func TestStaticGoMovedDeclarationsWithEdits(t *testing.T) {
	const base = `package sample
func run(a, b, c, d bool) bool {
    return a && b && c
}
func keep() int { return 7 }
`
	const head = `package sample
func run(a, b, c, d bool, e bool) bool {
    return a && b && c && d
}
`
	for _, tc := range []struct {
		name, constraint, path string
		status                 Status
	}{
		{"unconstrained", "", goMatcherMoved, Complete},
		{"filename variant", "", "moved_linux.go", Partial},
		{"tag variant", "//go:build linux\n\n", goMatcherMoved, Partial},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report := compareMatcherFixture(t, Go, map[string]string{goMatcherPrior: base}, map[string]string{
				goMatcherPrior: "package sample\nfunc keep() int { return 7 }\n",
				tc.path:        tc.constraint + head,
			})
			findings := matcherBooleanFindings(report)
			if report.Status != tc.status {
				t.Fatalf("status = %s, want %s, coverage = %+v", report.Status, tc.status, report.Coverage)
			}
			if tc.status == Partial {
				if len(findings) != 0 {
					t.Fatalf("uncertain variant produced findings: %+v", findings)
				}
				return
			}
			if len(findings) != 1 || findings[0].Path != tc.path || findings[0].Symbol != "run" {
				t.Fatalf("want growth in moved function, got %+v", findings)
			}
			assertTextMetric(t, findings[0].Base, 2)
			assertTextMetric(t, findings[0].Head, 3)
		})
	}
}

func TestStaticGoEditedClosuresInMatchedDeclarations(t *testing.T) {
	const base = `package sample
func run(a, b, c, d bool) {
    first(func() bool {
        return a && b && c
    })
    next(func() bool {
        return a || b || c || d
    })
}
func keep() int { return 7 }
`
	const head = `package sample
func run(a, b, c, d bool, e bool) {
    next(func() bool {
        return a || b || c
    })
    first(func() bool {
        return a && b && c && d
    })
}
`
	for _, tc := range []struct {
		name, path, source string
	}{
		{"same file", goMatcherPrior, head + "func keep() int { return 7 }\n"},
		{"moved", goMatcherMoved, head},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headFiles := map[string]string{goMatcherPrior: "package sample\nfunc keep() int { return 7 }\n"}
			headFiles[tc.path] = tc.source
			report := compareMatcherFixture(t, Go, map[string]string{goMatcherPrior: base}, headFiles)
			findings := matcherBooleanFindings(report)
			if report.Status != Complete || len(findings) != 1 {
				t.Fatalf("want growth only in first callback, got status %s and %+v", report.Status, findings)
			}
			if findings[0].Path != tc.path || findings[0].Range.StartLine != 6 {
				t.Fatalf("want growth only in first callback, got status %s and %+v", report.Status, findings)
			}
			assertTextMetric(t, findings[0].Base, 2)
			assertTextMetric(t, findings[0].Head, 3)
		})
	}
}

func TestStaticGoIndistinguishableEditedClosuresRemainPartial(t *testing.T) {
	const base = `package sample
func run(a, b, c, d bool) {
    next(func() bool {
        return a && b && c
    })
    next(func() bool {
        return a || b || c || d
    })
}
`
	const head = `package sample
func run(a, b, c, d bool) {
    next(func() bool {
        return a || b || c
    })
    next(func() bool {
        return a && b && c && d
    })
}
`
	before := map[string]string{goMatcherPrior: base}
	after := map[string]string{goMatcherPrior: head}
	report := compareMatcherFixture(t, Go, before, after)
	if report.Status != Partial || len(matcherBooleanFindings(report)) != 0 {
		t.Fatalf("competing callbacks should remain partial: %+v", report)
	}
}
