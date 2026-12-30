package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticJavaBranches(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "Test.java")
	writeFixtureSource(t, path, "class Test {}\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, `class Test {
    boolean next() { return true; }
    int duplicate(boolean a, boolean b) {
        if (a) return 1;
        else if (b) return 2;
        else if (\u0061) return 3;
        return 4;
    }
    int local(int value) {
        int local = value;
        if (local > 1) return 1;
        else if (local > 1) return 2;
        return 3;
    }
    int identical(boolean a) {
        if (a) { return 1; }
        else { /* same */ return 1; }
    }
    int choice(int n) {
        return switch (n) {
            case 1, 2 -> 5;
            case 3 -> 5;
            default -> 6;
        };
    }
    void colon(int n) {
        switch (n) {
            case 1:
            case 2: n = 5; break;
            case 3: n = 5; break;
            default: n = 6;
        }
    }
    void empty(boolean a, boolean b) {
        if (a) { /* empty */ }
        else if (b) ;
        try { next(); }
        catch (RuntimeException ignored) { /* empty */ }
    }
    int nested(boolean a, boolean b) {
        return a ? (b ? 5 : 6) : 7;
    }
    int effects(boolean a, Boolean boxed, int hit) {
        if (next()) return 1;
        else if (next()) return 2;
        if (a) return 3;
        else if (next()) return 4;
        else if (a) return 5;
        if (boxed) return 6;
        else if (boxed) return 7;
        if (++hit > 1) return 8;
        else if (++hit > 1) return 9;
        return 10;
    }
    Object literals(boolean a, boolean b) {
        if (a) return "return 1;";
        else return "return 2;";
    }
    java.util.function.IntSupplier separate(boolean a, boolean b) {
        return a ? (() -> b ? 1 : 2) : (() -> 3);
    }
    void fallthrough(int n) {
        switch (n) {
            case 1: n = 5;
            case 2: n = 5;
            default: n = 6;
        }
    }
}
`)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	result, err := selection.Analyze(t.Context(), DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	want := map[RuleID][]int{
		DuplicateConditions:   {6, 12},
		IdenticalBranches:     {17},
		DuplicateSwitchCases:  {22, 30},
		EmptyConditionalBlock: {35, 36},
		EmptyCatch:            {38},
		NestedTernaryOperator: {41},
	}
	wantRelated := map[int]int{6: 4, 12: 11, 17: 16, 22: 21, 30: 29, 41: 41}
	for _, finding := range result.Findings {
		lines, ok := want[finding.RuleID]
		if !ok {
			continue
		}
		if len(lines) == 0 || finding.Range.StartLine != lines[0] {
			t.Errorf("unexpected Java branch finding %+v", finding)
			continue
		}
		want[finding.RuleID] = lines[1:]
		if finding.RuleID == DuplicateConditions && finding.Range.StartLine == 6 &&
			(finding.Range.StartColumn != 17 || finding.Range.EndColumn != 25) {
			t.Errorf("Java Unicode condition has wrong physical range %+v", finding.Range)
		}
		if previous, ok := wantRelated[finding.Range.StartLine]; ok {
			if len(finding.Related) != 1 || finding.Related[0].Path != "Test.java" || finding.Related[0].Range.StartLine != previous {
				t.Errorf("missing related line %d for %+v", previous, finding)
			}
		}
	}
	for rule, lines := range want {
		if len(lines) > 0 {
			t.Errorf("missing %s at lines %v, coverage %+v", rule, lines, result.Coverage)
		}
	}
	if result.Status != Partial || len(result.Coverage) != 1 {
		t.Fatalf("unproven duplicate conditions should limit coverage: %+v", result.Coverage)
	}
	disabled := DefaultPolicy()
	for _, id := range typeRuleIDs() {
		settings := disabled.Rule(Java, id)
		settings.Enabled = false
		disabled.Rules[Java][id] = settings
	}
	for rule := range want {
		settings := disabled.Rule(Java, rule)
		settings.Enabled = false
		disabled.Rules[Java][rule] = settings
	}
	without, err := selection.Analyze(t.Context(), disabled)
	if err != nil || without.Status != Complete {
		t.Fatalf("disabled Java branch checks got status %s, error %v", without.Status, err)
	}
	for _, finding := range without.Findings {
		if _, ok := want[finding.RuleID]; ok {
			t.Errorf("disabled Java branch rule returned %+v", finding)
		}
	}
}

func TestStaticJavaSwitchBranchReplacement(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "Choice.java")
	const source = `class Choice {
    int select(int n, boolean flag) {
        switch (n) {
            case 1:
            case 2: if (flag) break; else return 6;
            case 3: if (flag) break; else return 6;
            default: return 4;
        }
        return 8;
    }
    int fallsThrough(int n, boolean flag) {
        switch (n) {
            case 1: if (flag) return 6;
            case 2: if (flag) return 6;
            default: return 4;
        }
    }
    void handle() {
        try { call(1); } catch (RuntimeException e) { }
        try { call(2); } catch (RuntimeException e) { throw e; }
    }
}
`
	writeFixtureSource(t, path, source)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, strings.NewReplacer(
		"case 3:", "case 9:",
		"call(1); } catch (RuntimeException e) { }", "call(1); } catch (RuntimeException e) { throw e; }",
		"call(2); } catch (RuntimeException e) { throw e; }", "call(2); } catch (RuntimeException e) { }",
	).Replace(source))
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
	for _, id := range typeRuleIDs() {
		settings := policy.Rule(Java, id)
		settings.Enabled = false
		policy.Rules[Java][id] = settings
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || len(result.Findings) != 2 {
		t.Fatalf("unexpected switch result: %s, findings %+v, error %v", result.Status, result.Findings, err)
	}
	finding := result.Findings[0]
	if finding.RuleID != DuplicateSwitchCases || finding.Range.StartLine != 6 || finding.Range.StartColumn != 21 ||
		len(finding.Related) != 1 || finding.Related[0].Range.StartLine != 5 || finding.Related[0].Range.StartColumn != 21 {
		t.Fatalf("wrong case replacement locations: %+v", finding)
	}
	if finding = result.Findings[1]; finding.RuleID != EmptyCatch || finding.Range.StartLine != 20 || len(finding.Related) != 0 {
		t.Fatalf("wrong catch replacement: %+v", finding)
	}
}

func TestJavaInitializerBranches(t *testing.T) {
	const source = `class Sample {
	static { try { work(); } catch (Exception ignored) {} }
	{ try { work(); } catch (Exception ignored) { /* TODO */ } }
	int field = true ? false ? 1 : 2 : 3;
	Object nested = new Object() { { try { work(); } catch (Exception ignored) {} } };
	void work() {}
}
`
	result := pinnedStructuralResult(t, nil, map[string]string{"Sample.java": source}, DefaultPolicy())
	assertOutsideBranches(t, result, map[RuleID]int{EmptyCatch: 3, NestedTernaryOperator: 1})
}
