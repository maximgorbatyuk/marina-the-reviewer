package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticJavaTypeParts(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const before = `package fixtures.alpha;
import fixtures.support.Component;
abstract class Service<T> {
    Component first;
    Service(Component first) { this.first = first; }
    abstract int route(int value);

    boolean check(boolean a) {
        return a;
    }
}
`
	const after = `package fixtures.alpha;
import fixtures.support.*;
abstract class Service<T> {
    Component first, second;
    Task task;
    Service(Component first) { this.first = first; }
    abstract int route(int value);

    boolean check(boolean a, boolean b, boolean... values) {
        return a && b;
    }
    abstract int route(String value);
    static class Detail { int detailField; int detail(int v) { return v; } }
}
`
	changed := filepath.Join(repo, "Service.java")
	writeFixtureSource(t, changed, before)
	writeFixtureSource(t, filepath.Join(repo, "Unrelated.java"), "package fixtures.beta; class Service<T> { int unrelated, other; }\n")
	writeFixtureSource(t, filepath.Join(repo, "Component.java"), "package fixtures.support; public class Component {}\n")
	writeFixtureSource(t, filepath.Join(repo, "Task.java"), "package fixtures.support; public class Task {}\n")
	writeFixtureSource(t, filepath.Join(repo, "String.java"), "package fixtures.alpha; class String {}\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, changed, after)
	head := commitFixture(t, repo, "head")
	result := runPinnedTypeAdapter(t, repo, base, head, Java, map[RuleID]int{
		MaxMethodsPerType: 2, MaxFieldsPerType: 1, MaxDependenciesPerType: 1,
		MaxReferencedTypes: 1, MaxBooleanParameters: 1,
	})
	assertPinnedTypeAdapter(t, result, map[RuleID][2]int{
		MaxMethodsPerType: {2, 3}, MaxFieldsPerType: {1, 3}, MaxDependenciesPerType: {1, 2},
		MaxReferencedTypes: {1, 3}, MaxBooleanParameters: {1, 2},
	}, "Service.java")
}

func TestStaticJavaUnresolvedTypeLimitsOnlyTypeUses(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "README"), "sample\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, filepath.Join(repo, "Service.java"), `import absent.api.External;
class Service {
    External dependency;
    Service(External dependency) { this.dependency = dependency; }
    boolean check(boolean[] flags, Boolean boxed) { return false; }
}
`)
	head := commitFixture(t, repo, "head")
	result := runPinnedTypeAdapter(t, repo, base, head, Java, map[RuleID]int{
		MaxFieldsPerType: 0, MaxDependenciesPerType: 0, MaxReferencedTypes: 1, MaxBooleanParameters: 0,
	})
	if result.Status != Partial || len(result.Findings) != 1 || result.Findings[0].RuleID != MaxFieldsPerType {
		t.Fatalf("independent Java field check lost: %+v", result)
	}
	for _, file := range result.Coverage {
		for _, rule := range file.Rules {
			if (rule.RuleID == MaxDependenciesPerType || rule.RuleID == MaxReferencedTypes) && rule.Reason != "referenced_type_unresolved" {
				t.Errorf("missing unresolved import coverage: %+v", rule)
			}
		}
	}
}

func TestPinnedJavaStandardTypesAndShadowing(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "Service.java")
	const before = `package example;
import java.io.IOException;
class Service<T> {
    static class String {}
    String local;
    T generic;
}
`
	writeFixtureSource(t, path, before)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, before[:len(before)-2]+`
    java.lang.String standard;
    IOException first;
    java.io.IOException second;
    void process() throws Exception {}
}
`)
	head := commitFixture(t, repo, "head")
	result := runPinnedTypeAdapter(t, repo, base, head, Java, map[RuleID]int{
		MaxDependenciesPerType: 1, MaxReferencedTypes: 1,
	})
	assertPinnedTypeAdapter(t, result, map[RuleID][2]int{
		MaxDependenciesPerType: {1, 3}, MaxReferencedTypes: {1, 4},
	}, "Service.java")
}

func TestPinnedJavaReferenceLowerBound(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "Sample.java")
	const before = "class Sample { String first; }\n"
	const after = "import external.Unknown;\nclass Sample { String first; Exception second; Unknown third; }\n"
	writeFixtureSource(t, file, before)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, after)
	head := commitFixture(t, repo, "head")
	rule := map[RuleID]int{MaxReferencedTypes: 1}
	result := runPinnedTypeAdapter(t, repo, base, head, Java, rule)
	if result.Status != Partial || len(result.Findings) != 1 {
		t.Fatalf("the confirmed increase was lost: %s %+v", result.Status, result.Findings)
	}
	finding := result.Findings[0]
	if finding.Base == nil || *finding.Base != 1 || finding.Head != nil || finding.Delta != nil {
		t.Fatalf("inexact measurement exposed as exact: %+v", finding)
	}
	for _, coverage := range result.Coverage[0].Rules {
		if coverage.RuleID == MaxReferencedTypes && (coverage.Status != "violation" || coverage.EvidenceLimited ||
			len(coverage.Limitations) != 1 || coverage.Limitations[0].Dependency != "external.Unknown") {
			t.Fatalf("missing hard limitation on a confirmed violation: %+v", coverage)
		}
	}
	writeFixtureSource(t, file, "import external.Other;\nclass Sample { String first; Other previous; }\n")
	unknownBase := commitFixture(t, repo, "incomplete base")
	writeFixtureSource(t, file, after)
	head = commitFixture(t, repo, "second head")
	result = runPinnedTypeAdapter(t, repo, unknownBase, head, Java, rule)
	if result.Status != Partial || len(result.Findings) != 0 {
		t.Fatalf("uncertain base produced an unproven increase: %s %+v", result.Status, result.Findings)
	}
}

func TestPinnedJavaLambdaBooleanTarget(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "Flags.java"), `interface Flags {
    void accept(boolean primitive, Boolean boxed, boolean[] array);
}
`)
	source := filepath.Join(repo, "Sample.java")
	writeFixtureSource(t, source, "class Sample {}\n")
	base := commitFixture(t, repo, "base")
	const code = `class Sample {
    void register(Flags callback) {}
    void test() {
        Flags local = (primitive, boxed, array) -> {};
        register((primitive, boxed, array) -> {});
    }
}
`
	writeFixtureSource(t, source, code)
	head := commitFixture(t, repo, "head")
	policy := map[RuleID]int{MaxBooleanParameters: 0}
	result := runPinnedTypeAdapter(t, repo, base, head, Java, policy)
	if result.Status != Complete || len(result.Findings) != 2 {
		t.Fatalf("want two proven lambda targets: %s %+v", result.Status, result.Findings)
	}
	for _, finding := range result.Findings {
		if finding.Head == nil || *finding.Head != 1 {
			t.Fatalf("boxed or array parameter counted as primitive: %+v", finding)
		}
	}
	writeFixtureSource(t, source, "interface Other { void accept(int first, Boolean boxed, boolean[] array); }\n"+
		strings.Replace(code, "    void test()", "    void register(Other callback) {}\n    void test()", 1))
	head = commitFixture(t, repo, "ambiguous head")
	result = runPinnedTypeAdapter(t, repo, base, head, Java, policy)
	if result.Status != Partial || len(result.Findings) != 1 {
		t.Fatalf("an ambiguous overload should leave only the assignment proof: %s %+v", result.Status, result.Findings)
	}
}

func runPinnedTypeAdapter(t *testing.T, repo, base, head string, language Language, thresholds map[RuleID]int) Result {
	t.Helper()
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for id, existing := range policy.Rules[language] {
		threshold, enabled := thresholds[id]
		existing.Enabled = enabled
		if enabled {
			existing.Threshold = threshold
		}
		policy.Rules[language][id] = existing
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func assertPinnedTypeAdapter(t *testing.T, result Result, want map[RuleID][2]int, path string) {
	t.Helper()
	if result.Status != Complete || len(result.Findings) != len(want) {
		t.Fatalf("expected %d type findings, got %s %+v; coverage %+v", len(want), result.Status, result.Findings, result.Coverage)
	}
	for _, finding := range result.Findings {
		expected, ok := want[finding.RuleID]
		if !ok || finding.Path != path || finding.Base == nil || finding.Head == nil || *finding.Base != expected[0] || *finding.Head != expected[1] {
			t.Errorf("incorrect type measurement: %+v, want %v", finding, expected)
		}
		delete(want, finding.RuleID)
	}
}
