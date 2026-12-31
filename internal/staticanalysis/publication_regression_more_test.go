package staticanalysis

import (
	"fmt"
	"strings"
	"testing"
)

func TestPublicationRegressionGrouping(t *testing.T) {

	t.Run("unrelated log from a separate scenario", func(t *testing.T) {
		const pre = `class ReportTest {
    @Test void check() {
      var failure = sanitize("some-marker");
      assertThat(failure.getMessage()).doesNotContain("some-marker");
      var event = getNetworkEvent();
    }
  }`
		post := strings.Replace(pre, "var event = getNetworkEvent();", `var event = getNetworkEvent();
      assertThat(event.getFormattedMessage()).doesNotContain("some-marker");`, 1)
		assertNoLiteralPublication(t, map[string]string{"ReportTest.java": pre}, map[string]string{"ReportTest.java": post})
	})
	t.Run("same overload names but no real Feign client", func(t *testing.T) {
		const g = `package first;
class Codec {
    String key = "wrong.Client#apply(String)";
    boolean check(String value) { return key.equals(value); }
}`
		const types = `package another;
class Client {
    int apply(String value) { return 1; }
}`
		const first = `class FirstTest {
    @Test void firstScenario() { one.decode("wrong.Client#apply(String)"); }
}`
		const second = `class SecondTest {
    @Test void otherScenario() { two.decode("wrong.Client#apply(String)"); }
}`
		assertNoLiteralPublication(t, map[string]string{"Client.java": types, "FirstTest.java": first, "SecondTest.java": second}, map[string]string{"Codec.java": g, "Client.java": types, "FirstTest.java": first, "SecondTest.java": second})
	})
	t.Run("one extraction across the method and literal detectors", func(t *testing.T) {
		const part = `    ReflectionTestUtils.setField(config, "stateField", strict);
    verifyRun();
`
		method := func(name string) string { return "  @Test void " + name + "() {\n" + part + "  }\n" }
		header := "class ExampleTest {\n  Config config;\n"
		pre := header + method("before") + "}\n"
		post := header + method("before") + method("after") + "}\n"
		policy := structurePublicationPolicy(Java, DuplicateStringLiterals)
		settings := DefaultPolicy().Rule(Java, DuplicateMethods)
		settings.Enabled = true
		policy.Rules[Java][DuplicateMethods] = settings
		other := `class Other { String label = "stateField"; }`
		report := pinnedStructuralResult(t, map[string]string{"ExampleTest.java": pre, "Other.java": other}, map[string]string{"ExampleTest.java": post, "Other.java": other}, policy)
		assertSinglePublication(t, report.Findings, DuplicateMethods, "ExampleTest.java")
		assertDuplicateCause(t, report.Findings, DuplicateStringLiterals)
	})
	t.Run("same prefix duplicated body overlap", func(t *testing.T) {
		var calls strings.Builder
		for i := 0; i < 12; i++ {
			fmt.Fprintf(&calls, "    recorder.record(data, %d);\n", i)
		}
		method := func(name, rest string) string {
			return "  void " + name + "(Input data) {\n" + calls.String() + rest + "  }\n"
		}
		pre := "class Example {\n" + method("before", "") + "}\n"
		post := "class Example {\n" + method("before", "") + method("after", "") + method("extra", "    other();\n") + "}\n"
		policy := structurePublicationPolicy(Java, DuplicateCodeBlocks)
		settings := DefaultPolicy().Rule(Java, DuplicateMethods)
		settings.Enabled = true
		policy.Rules[Java][DuplicateMethods] = settings
		report := pinnedStructuralResult(t, map[string]string{"Example.java": pre}, map[string]string{"Example.java": post}, policy)
		assertSinglePublication(t, report.Findings, "", "Example.java")
	})
	t.Run("common word consumes publication budget in independent files", func(t *testing.T) {
		var bulk strings.Builder
		bulk.WriteString("class Bulk { void handle() {\n")
		bulk.WriteString(strings.Repeat("map.get(\"alphabet\");\n", 2100))
		bulk.WriteString("} }\n")
		before := map[string]string{"A.java": bulk.String()}
		after := map[string]string{"A.java": bulk.String() + `class Other { void h() { dict.get("alphabet"); } }`, "Z.java": `class Report {
      void data(Map map) {
        map.get("zebraKey");
        map.put("zebraKey", value);
        count("zebraKey");
      }
    }`}
		report := pinnedStructuralResult(t, before, after, structurePublicationPolicy(Java, DuplicateStringLiterals))
		assertSinglePublication(t, report.Findings, DuplicateStringLiterals, "Z.java")
		if report.Status != Complete {
			t.Errorf("old occurrences made fresh evidence incomplete: %+v", report.Coverage)
		}
	})
}
