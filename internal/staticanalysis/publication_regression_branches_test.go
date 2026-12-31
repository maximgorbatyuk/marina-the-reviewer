package staticanalysis

import (
	"fmt"
	"strings"
	"testing"
)

func TestPublicationRegressionBranches(t *testing.T) {
	t.Run("duplicate stable branch offers two discussions", func(t *testing.T) {
		const pre = `class Control {
    int read(boolean ready, boolean hot) {
        if (ready) {
            return 2;
        } else if (hot) {
            return 3;
        }
        return 1;
    }
}`
		after := strings.ReplaceAll(strings.ReplaceAll(pre, "else if (hot)", "else if (ready)"), "return 3;", "return 2;")
		report := pinnedStructuralResult(t, map[string]string{"Control.java": pre}, map[string]string{"Control.java": after}, DefaultPolicy())
		assertSinglePublication(t, report.Findings, DuplicateConditions, "Control.java")
		assertDuplicateCause(t, report.Findings, IdenticalBranches)
	})
	t.Run("duplicate stable branch offers two discussions inserted", func(t *testing.T) {
		const pre = `class Control {
    int read(boolean ready, boolean hot) {
        if (ready) {
            return 2;
        }
        return 1;
    }
}`
		after := strings.Replace(pre, "        }", `        } else if (ready) {
            return 2;
        }`, 1)
		report := pinnedStructuralResult(t, map[string]string{"Control.java": pre}, map[string]string{"Control.java": after}, DefaultPolicy())
		assertSinglePublication(t, report.Findings, DuplicateConditions, "Control.java")
		assertDuplicateCause(t, report.Findings, IdenticalBranches)
	})
	t.Run("CSharp namespaced executable blocks", func(t *testing.T) {
		var calls strings.Builder
		for i := 0; i < 12; i++ {
			fmt.Fprintf(&calls, "    recorder.Record(data, %d);\n", i)
		}
		method := func(name, rest string) string {
			return "  void " + name + "(Input data) {\n" + calls.String() + rest + "  }\n"
		}
		pre := "namespace Example;\nclass Example {\n" + method("Before", "") + "}\n"
		post := "namespace Example;\nclass Example {\n" + method("Before", "") + method("After", "    Extra();\n") + "}\n"
		report := pinnedStructuralResult(t, map[string]string{"Example.cs": pre}, map[string]string{"Example.cs": post}, structurePublicationPolicy(CSharp, DuplicateCodeBlocks))
		if len(report.Findings) != 1 || report.Findings[0].RuleID != DuplicateCodeBlocks {
			t.Fatalf("missing executable block: %+v", report.Findings)
		}
	})
}
