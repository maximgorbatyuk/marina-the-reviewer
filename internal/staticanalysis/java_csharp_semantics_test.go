package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticSemanticEvidenceManaged(t *testing.T) {
	cases := []struct {
		name, path, base, head string
		language               Language
	}{
		{
			name: "Java", path: "Sample.java", language: Java,
			base: "class Sample {}\n",
			head: `import java.util.List;
class Sample {
    void positive(boolean ready) {
        int idle = 0;
        int read = 1;
        read = read;
        if (ready == true) use(read);
        if (ready) { return; } else { use(read); }
        return;
        use(read);
    }
    void control(boolean ready, int field) {
        int captured = 2;
        Runnable action = () -> use(captured);
        action.run();
        field = 1;
        use(field);
        if (ready) { use(field); } else { use(0); }
    }
    void use(int value) {}
}
`,
		},
		{
			name: "CSharp", path: "Sample.cs", language: CSharp,
			base: "class Sample {}\n",
			head: `using Extra = System.DateTime;
class Sample {
    void Positive(bool ready) {
        int idle = 0;
        int read = 1;
        read = read;
        if (ready == true) Use(read);
        if (ready) { return; } else { Use(read); }
        return;
        Use(read);
    }
    void Control(bool ready, int field) {
        int captured = 2;
        System.Action action = () => Use(captured);
        action();
        field = 1;
        Use(field);
        if (ready) { Use(field); } else { Use(0); }
    }
    void Use(int value) {}
}
`,
		},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			want := map[RuleID]int{
				"UNUSED_IMPORT": 1, "UNUSED_VARIABLE": 4, "SELF_ASSIGNMENT": 6,
				"REDUNDANT_BOOLEAN_COMPARISON": 7, "UNNECESSARY_ELSE": 8, "UNREACHABLE_CODE": 10,
			}
			result := managedSemanticFixture(t, test.language, test.path, test.base, test.head, func(id RuleID) bool { return want[id] > 0 })
			for _, finding := range result.Findings {
				if want[finding.RuleID] != finding.Range.StartLine || finding.Path != test.path {
					t.Errorf("unexpected semantic finding: %+v", finding)
				}
				delete(want, finding.RuleID)
			}
			if len(want) != 0 {
				t.Fatalf("missing semantic findings %v; actual findings %v", want, result.Findings)
			}
		})
	}
}

func TestStaticSemanticEvidenceManagedUnproved(t *testing.T) {
	for _, test := range []struct {
		path, source string
		language     Language
	}{
		{
			path: "Unproved.java", language: Java,
			source: `import java.util.*;
class Unproved {
    int field;
    void work(Boolean boxed, Object input) {
        this.field = this.field;
        if (boxed == true) use(0);
        if (input instanceof String text) use(text.length());
        outer: { if (boxed) break outer; use(1); }
        if (boxed) { return; } else { use(2); }
    }
    void use(int value) {}
}
`,
		},
		{
			path: "Unproved.cs", language: CSharp,
			source: `using System;
class Unproved {
    int Property { get; set; }
    void Work(bool? boxed, object input) {
        this.Property = this.Property;
        if (boxed == true) Use(0);
        if (input is string text) Use(text.Length);
        if (boxed == true) goto Target;
        if (boxed == false) { return; } else { Use(1); }
    Target: Use(2);
    }
    void Use(int value) {}
    System.Collections.Generic.IEnumerable<int> Consequence() {
        yield return 1;
        Use(3);
    }
}
`,
		},
	} {
		t.Run(test.path, func(t *testing.T) {
			want := map[RuleID]bool{
				UnusedImport: false, UnusedVariable: false, SelfAssignment: false,
				RedundantBooleanComparison: false, UnnecessaryElse: false, UnreachableCode: false,
			}
			result := managedSemanticFixture(t, test.language, test.path, "class Unproved {}\n", test.source, func(id RuleID) bool {
				_, exists := want[id]
				return exists
			})
			if len(result.Findings) != 0 || result.Status != Partial {
				t.Fatalf("unproved cases were reported or silently passed: %s, %+v", result.Status, result.Findings)
			}
			for _, file := range result.Coverage {
				for _, rule := range file.Rules {
					if test.language == Java && rule.RuleID == UnusedVariable && rule.Status == "passed" {
						want[rule.RuleID] = true
					} else if _, expected := want[rule.RuleID]; expected && rule.Status == "limited" && rule.Reason != "" {
						want[rule.RuleID] = true
					}
				}
			}
			for id, limited := range want {
				if !limited {
					t.Errorf("%s was not limited: %+v", id, result.Coverage)
				}
			}
		})
	}
}

func TestStaticJavaPatternBindingsAndCaptures(t *testing.T) {
	const source = `class Example {
    void use(Object value) {}
    void test(Object source) {
        int captured = 1;
        int shadowed = 2;
        class Local {
            int shadowed = 3;
            void read() { use(captured); use(shadowed); }
        }
        new Local().read();
        if (!(source instanceof String label) || label.isEmpty()) return;
        use(label);
        if (source instanceof String unusedPattern) use(source);
        int capturedByAnonymous = 4;
        Runnable run = new java.lang.Runnable() {
            public void run() { use(capturedByAnonymous); }
        };
        run.run();
    }
}
`
	result := managedSemanticFixture(t, Java, "Example.java", "class Example {}\n", source, func(id RuleID) bool {
		return id == UnusedVariable
	})
	if result.Status != Complete || len(result.Findings) != 2 ||
		result.Findings[0].Range.StartLine != 5 || result.Findings[1].Range.StartLine != 13 {
		t.Fatalf("only the shadowed local and the unread pattern should be reported: %s %+v", result.Status, result.Findings)
	}
}

func TestStaticJavaUnprovedPatternRetainsOtherUnusedBindings(t *testing.T) {
	const source = `class Example {
    boolean test(Object source) {
        int idle = 1;
        return source instanceof String label;
    }
}
`
	result := managedSemanticFixture(t, Java, "Example.java", "class Example {}\n", source,
		func(id RuleID) bool { return id == UnusedVariable })
	if result.Status != Partial || len(result.Findings) != 1 || result.Findings[0].Range.StartLine != 3 {
		t.Fatalf("the unchecked pattern should retain independent evidence: %s %+v", result.Status, result.Findings)
	}
	for _, rule := range result.Coverage[0].Rules {
		if rule.RuleID == UnusedVariable && (rule.Status != "violation" || rule.Reason != "java_pattern_scope_unresolved") {
			t.Fatalf("missing local pattern limitation: %+v", rule)
		}
	}
}

func TestStaticManagedUnusedImportDeltaWithOpaqueImport(t *testing.T) {
	for _, test := range []struct {
		path, retained, added string
		language              Language
	}{
		{"Example.java", "import java.util.*;\nimport java.util.Map;\n", "import java.util.List;\n", Java},
		{"Example.cs", "using System;\nusing Prior = System.Uri;\n", "using Extra = System.DateTime;\n", CSharp},
	} {
		t.Run(test.path, func(t *testing.T) {
			result := managedSemanticFixture(t, test.language, test.path, test.retained+"class Example {}\n",
				test.retained+test.added+"class Example {}\n", func(id RuleID) bool { return id == UnusedImport })
			if result.Status != Partial || len(result.Findings) != 1 || result.Findings[0].RuleID != UnusedImport || result.Findings[0].Range.StartLine != 3 {
				t.Fatalf("an unrelated opaque import suppressed the exact new unused import: %s, %+v", result.Status, result.Findings)
			}
		})
	}
}

func TestStaticJavaExplicitStaticImports(t *testing.T) {
	const source = `import static support.Tools.FLAG;
import static support.Tools.call;
import static support.Tools.shadowed;
import static support.Tools.referenced;
import static support.Tools.other;
import support.Tools;
import static support.Tools.Nested;
import static support.Tools.written;
class Example {
    Nested typed;
    int shadowed() { return 0; }
    int run() {
        int other = 1;
        Runnable action = Tools::referenced;
        action.run();
        written = other;
        return call() + FLAG + shadowed() + other;
    }
}
`
	result := managedSemanticFixture(t, Java, "Example.java", "class Example {}\n", source, func(id RuleID) bool {
		return id == UnusedImport
	})
	if result.Status != Complete || len(result.Findings) != 3 {
		t.Fatalf("expected three unused static imports: %s %+v", result.Status, result.Findings)
	}
	for i, line := range []int{3, 4, 5} {
		if result.Findings[i].Range.StartLine != line {
			t.Errorf("want unused import at line %d: %+v", line, result.Findings[i])
		}
	}
}

func TestStaticManagedSemanticEscapedBinding(t *testing.T) {
	for _, test := range []struct {
		path, boolean string
		language      Language
	}{
		{"Example.java", "boolean", Java},
		{"Example.cs", "bool", CSharp},
	} {
		t.Run(test.path, func(t *testing.T) {
			source := "class Example {\n    int sample(" + test.boolean + " flag) {\n" +
				"        int \\u0076alue = 1;\n        \\u0066lag = flag;\n        return value;\n    }\n}\n"
			result := managedSemanticFixture(t, test.language, test.path, "class Example {}\n", source,
				func(id RuleID) bool { return id == SelfAssignment || id == UnusedVariable })
			if result.Status != Complete || len(result.Findings) != 1 || result.Findings[0].RuleID != SelfAssignment ||
				result.Findings[0].Range.StartLine != 4 || result.Findings[0].Range.StartColumn != 9 || result.Findings[0].Range.EndColumn != 25 {
				t.Fatalf("escaped identifiers need the same lexical binding and physical range: %s, %+v", result.Status, result.Findings)
			}
		})
	}
}

func TestStaticCSharpExpressionTreeComparison(t *testing.T) {
	const source = `class Example {
    bool Inspect(bool flag) {
        System.Linq.Expressions.Expression<System.Func<bool, bool>> projected = (bool ready) => ready == true;
        System.Func<bool, bool> executed = (bool ready) => { return ready == false; };
        return flag == true && executed(false);
    }
}
`
	result := managedSemanticFixture(t, CSharp, "Example.cs", "class Example {}\n", source,
		func(id RuleID) bool { return id == RedundantBooleanComparison })
	if result.Status != Partial || len(result.Findings) != 2 || result.Findings[0].Range.StartLine != 4 || result.Findings[1].Range.StartLine != 5 {
		t.Fatalf("only the statement lambda and method should permit simplification: %s, %+v", result.Status, result.Findings)
	}
	for _, rule := range result.Coverage[0].Rules {
		if rule.RuleID == RedundantBooleanComparison && rule.Reason != "csharp_expression_tree_target_unresolved" {
			t.Fatalf("expression tree uncertainty was lost: %+v", rule)
		}
	}
}

func TestStaticManagedSemanticBranchDelta(t *testing.T) {
	for _, test := range []struct {
		path, boolean string
		language      Language
	}{
		{"Logic.java", "boolean", Java},
		{"Logic.cs", "bool", CSharp},
	} {
		t.Run(test.path, func(t *testing.T) {
			const prefix = "class Logic {\n    int Inspect("
			method := test.boolean + " flag) {\n        if (flag) {\n"
			const elseArm = "        } else {\n"
			const suffix = "        }\n    }\n}\n"
			base := prefix + method + "            int slot = 1;\n            flag = flag; return 1;\n" +
				elseArm + "            int slot = 2;\n            return slot;\n" + suffix
			head := prefix + method + "            int slot = 1;\n            return slot;\n" +
				elseArm + "            int slot = 2;\n            flag = flag; return 2;\n" + suffix
			enabled := func(id RuleID) bool { return id == SelfAssignment || id == UnusedVariable }
			result := managedSemanticFixture(t, test.language, test.path, base, head, enabled)
			if result.Status != Complete || len(result.Findings) != 2 || result.Findings[0].RuleID != UnusedVariable || result.Findings[0].Range.StartLine != 7 ||
				result.Findings[1].RuleID != SelfAssignment || result.Findings[1].Range.StartLine != 8 {
				t.Fatalf("expected findings from only the new branch: %s, %+v", result.Status, result.Findings)
			}
			shifted := managedSemanticFixture(t, test.language, test.path, head, "\n// Shift both branches.\n"+head, enabled)
			if shifted.Status != Complete || len(shifted.Findings) != 0 {
				t.Fatalf("a line shift changed the identity of existing findings: %s, %+v", shifted.Status, shifted.Findings)
			}
		})
	}
}

func managedSemanticFixture(t *testing.T, language Language, path, before, after string, enable func(RuleID) bool) Result {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, path)
	writeFixtureSource(t, file, before)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, after)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head, ExactBase: true})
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
		setting.Enabled = enable(id)
		policy.Rules[language][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
