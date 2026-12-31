package staticanalysis

import (
	"fmt"
	"strings"
	"testing"
)

func assertNoLiteralPublication(t *testing.T, before, after map[string]string) {
	t.Helper()
	findings := literalPublicationFindings(t, before, after)
	if len(findings) == 0 {
		t.Fatal("missing retained literal measurements")
	}
	for _, finding := range findings {
		if eligible, _ := literalPublicationDecision(t, finding); eligible {
			t.Errorf("unexpected recommendation: %s:%d %s", finding.Path, finding.Range.StartLine, finding.Message)
		}
	}
}

func assertSinglePublication(t *testing.T, findings []Finding, rule RuleID, path string) {
	t.Helper()
	var published []Finding
	for _, finding := range findings {
		if finding.Publication != nil && finding.Publication.InlineEligible {
			published = append(published, finding)
		}
	}
	if len(published) != 1 || (rule != "" && published[0].RuleID != rule) || published[0].Path != path {
		t.Errorf("expected one recommendation for %s in %s, got %+v", rule, path, published)
	}
}

func assertDuplicateCause(t *testing.T, findings []Finding, rule RuleID) {
	t.Helper()
	for _, finding := range findings {
		if finding.RuleID == rule && finding.Publication != nil && finding.Publication.SuppressionReason == "duplicate_cause" {
			return
		}
	}
	t.Errorf("missing retained %s diagnostic with duplicate cause", rule)
}

func TestPublicationRegressionLiteralLineage(t *testing.T) {

	t.Run("independent map ownership", func(t *testing.T) {
		const pre = `class Report {
    void append(Map accountMetadata, Map serviceHealth) {
        if (accountMetadata.get("stateKey") != null) {
            serviceHealth.clear();
        }
    }
}`
		post := strings.Replace(pre, "serviceHealth.clear();", `serviceHealth.put("stateKey", computeHealth());`, 1)
		other := `class Fixture { String state = "stateKey"; }`
		assertNoLiteralPublication(t, map[string]string{"Report.java": pre, "Fixture.java": other}, map[string]string{"Report.java": post, "Fixture.java": other})
	})
	t.Run("separate tree sources same mapper", func(t *testing.T) {
		const pre = `class Report {
    void account(byte[] accountPayload) {
        var account = mapper.readTree(accountPayload);
        account.path("stateKey");
    }
    void health(byte[] healthPayload) {
        var report = mapper.readTree(healthPayload);
        report.path("otherKey");
    }
}`
		post := strings.Replace(pre, `report.path("otherKey")`, `report.path("stateKey")`, 1)
		other := `class Fixture { String state = "stateKey"; }`
		assertNoLiteralPublication(t, map[string]string{"Report.java": pre, "Fixture.java": other}, map[string]string{"Report.java": post, "Fixture.java": other})
	})
	t.Run("parsed inputs follow the binding at each call", func(t *testing.T) {
		const report = `class Report {
    void run(byte[] account, byte[] health) {
        byte[] source = account;
        readAccount(source);
        readHealth(source);
    }
    void readAccount(byte[] payload) {
        var parsed = mapper.readTree(payload);
        parsed.path("stateKey");
    }
    void readHealth(byte[] payload) {
        var parsed = mapper.readTree(payload);
        parsed.path("otherKey");
    }
}`
		const other = `class Fixture { String state = "stateKey"; }`
		for _, tc := range []struct {
			name, source string
			publish      bool
		}{
			{"same binding", report, true},
			{"rebound binding", strings.Replace(report, "readHealth(source);", "source = health; readHealth(source);", 1), false},
			{"separate declarations", strings.Replace(report, "byte[] source = account;\n        readAccount(source);\n        readHealth(source);",
				"{ byte[] source = account; readAccount(source); }\n        { byte[] source = health; readHealth(source); }", 1), false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := map[string]string{"Report.java": tc.source, "Fixture.java": other}
				after := map[string]string{"Report.java": strings.Replace(tc.source, "otherKey", "stateKey", 1), "Fixture.java": other}
				if tc.publish {
					assertSinglePublication(t, literalPublicationFindings(t, before, after), DuplicateStringLiterals, "Report.java")
				} else {
					assertNoLiteralPublication(t, before, after)
				}
			})
		}
	})
	t.Run("same map name after reassignment", func(t *testing.T) {
		const pre = `class Report {
    void append(Map accountMetadata, Map serviceHealth) {
        Map current = accountMetadata;
        if (current.get("stateKey") != null) {
            current = serviceHealth;
            current.clear();
        }
    }
}`
		post := strings.Replace(pre, "current.clear();", `current.put("stateKey", computeHealth());`, 1)
		other := `class Fixture { String state = "stateKey"; }`
		assertNoLiteralPublication(t, map[string]string{"Report.java": pre, "Fixture.java": other}, map[string]string{"Report.java": post, "Fixture.java": other})
	})
	t.Run("duplicate methods and blocks", func(t *testing.T) {
		var calls strings.Builder
		for i := 0; i < 12; i++ {
			fmt.Fprintf(&calls, "    recorder.record(data, %d);\n", i)
		}
		method := func(name string) string { return "  void " + name + "(Input data) {\n" + calls.String() + "  }\n" }
		pre := "class Example {\n" + method("before") + "}\n"
		post := "class Example {\n" + method("before") + method("after") + "}\n"
		policy := structurePublicationPolicy(Java, DuplicateCodeBlocks)
		settings := DefaultPolicy().Rule(Java, DuplicateMethods)
		settings.Enabled = true
		policy.Rules[Java][DuplicateMethods] = settings
		report := pinnedStructuralResult(t, map[string]string{"Example.java": pre}, map[string]string{"Example.java": post}, policy)
		assertSinglePublication(t, report.Findings, "", "Example.java")
	})
	t.Run("non-executable repeated field declarations", func(t *testing.T) {
		var fields strings.Builder
		for i := 0; i < 12; i++ {
			fmt.Fprintf(&fields, "    private static final int FIELD_%d = %d;\n", i, i)
		}
		makeSource := func(owner string) string { return "class " + owner + " {\n" + fields.String() + "}\n" }
		report := pinnedStructuralResult(t, map[string]string{"First.java": makeSource("First")}, map[string]string{"First.java": makeSource("First"), "Second.java": makeSource("Second")}, structurePublicationPolicy(Java, DuplicateCodeBlocks))
		if len(report.Findings) != 0 {
			t.Fatalf("declarations produced block findings: %+v", report.Findings)
		}
	})
	t.Run("executable bodies inside field declarations", func(t *testing.T) {
		var calls strings.Builder
		for i := range 12 {
			fmt.Fprintf(&calls, "        recorder.record(data, %d);\n", i)
		}
		field := func(name, extra string) string {
			return "    final Runnable " + name + " = () -> {\n" + calls.String() + "        " + extra + "();\n    };\n"
		}
		before := "class Report {\n" + field("previous", "first") + "}\n"
		after := "class Report {\n" + field("previous", "first") + field("next", "second") + "}\n"
		report := pinnedStructuralResult(t, map[string]string{"Report.java": before}, map[string]string{"Report.java": after},
			structurePublicationPolicy(Java, DuplicateCodeBlocks))
		if len(report.Findings) != 1 || report.Findings[0].Head == nil || *report.Findings[0].Head != 12 {
			t.Fatalf("missing executable calls inside field initializer: %+v", report.Findings)
		}
	})
	t.Run("new target moved plus scattered growth", func(t *testing.T) {
		const pre = `class Report {
      void handle(Map input, Map result) {
        if (result.get("stateKey") != null) {
          result.clear();
        }
      }
      void append(Map result) {
        result.put("stateKey", computeHealth());
      }
    }`
		const post = `class Report {
      void handle(Map input, Map result) {
        if (result.get("stateKey") != null) {
          result.put("stateKey", computeHealth());
        }
      }
      void append(Map result) {
        result.clear();
      }
    }`
		other := `class Fixture { String state = "stateKey"; }`
		after := `class Fixture { String state = "stateKey"; String copy = "stateKey"; }`
		assertNoLiteralPublication(t, map[string]string{"Report.java": pre, "Fixture.java": other}, map[string]string{"Report.java": post, "Fixture.java": after})
		for _, finding := range literalPublicationFindings(t, map[string]string{"Report.java": pre, "Fixture.java": other}, map[string]string{"Report.java": post, "Fixture.java": after}) {
			if finding.Path == "Report.java" && finding.Range.StartLine == 4 && finding.Publication.SuppressionReason == "moved_only" {
				return
			}
		}
		t.Fatal("moved write did not retain its movement reason")
	})
}
