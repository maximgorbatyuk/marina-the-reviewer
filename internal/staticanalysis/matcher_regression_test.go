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
