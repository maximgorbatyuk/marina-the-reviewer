package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticCSharpPinnedBranches(t *testing.T) {
	const source = `class Sample {
    void Compare(bool first, bool second) {
        if (first) Use(1);
        else if (second) Use(2);
        else if (second) Use(3); // repeated
        if (first) Use(4);
        else Use(4); // identical
        if (first) { /* explanation only */ } // empty if
        else if (second) { { ; } } // empty else-if
        else { } // empty else
        if (first) Use(5);
    }
    int Local() {
        int value = Read();
        if (value > 0) return 1;
        else if (value > 0) return 2; // local
        return 3;
    }
    void Cases(int value) {
        switch (value) {
            case 0:
            case 1: Use(6); break;
            case 2: Use(6); break; // duplicate section
            case 3: Use("Use(6)"); break;
            default: Use(7); break;
        }
    }
    int Expression(int value) => value switch {
        0 or 1 => 4,
        2 => 4, // duplicate arm
        _ => 5,
    };
    void Catch() {
        try { Use(8); }
        catch (FirstException e) when (Check(e)) { /* explanation only */ } // empty catch
        catch (SecondException) { ; } // empty catch semicolon
        catch { throw; }
    }
    int Nested(bool first, bool second) => first ?
        (second ? 1 : 2) : // nested consequence
        (second ? 3 : 4); // nested alternative
    int NestedCondition(bool first, bool second) =>
        (first ? second : !second) ? 1 : 2; // nested condition
    void Strings(string name) {
        if (name == "on") Use(1);
        else if (name == "on") Use(2); // string equality
    }
}
`
	const script = `#r "unavailable.dll"
#load "unavailable.csx"
bool option = true;
if (option) Use(1);
else if (option) Use(2); // duplicate script condition
`
	const before = `class Sample {
    void Compare(bool first, bool second) {
        if (first) Use(1);
        else if (second) Use(2);
        else if (first) Use(3);
    }
}
`
	result := pinnedCSharpBranches(t, map[string]string{"Sample.cs": before}, map[string]string{"Sample.cs": source, "Sample.csx": script})
	want := map[string]RuleID{
		"repeated": DuplicateConditions, "local": DuplicateConditions, "duplicate script condition": DuplicateConditions, "string equality": DuplicateConditions,
		"identical": IdenticalBranches, "duplicate section": DuplicateSwitchCases, "duplicate arm": DuplicateSwitchCases,
		"empty if": EmptyConditionalBlock, "empty else-if": EmptyConditionalBlock, "empty else": EmptyConditionalBlock,
		"empty catch": EmptyCatch, "empty catch semicolon": EmptyCatch,
		"nested consequence": NestedTernaryOperator, "nested alternative": NestedTernaryOperator, "nested condition": NestedTernaryOperator,
	}
	previous := map[string]string{
		"repeated": "(second) Use(2)", "local": "if (value > 0) return 1", "duplicate script condition": "if (option) Use(1)",
		"string equality": `if (name == "on") Use(1)`, "identical": "if (first) Use(4)", "duplicate section": "case 1: Use(6)",
		"duplicate arm": "0 or 1 => 4", "nested consequence": "=> first ?", "nested alternative": "=> first ?", "nested condition": "? 1 : 2",
	}
	if result.Status != Complete || len(result.Findings) != len(want) {
		t.Fatalf("got status %s, coverage %v and findings %+v", result.Status, result.Coverage, result.Findings)
	}
	for _, finding := range result.Findings {
		content := source
		if finding.Path == "Sample.csx" {
			content = script
		}
		lines := strings.Split(content, "\n")
		line := lines[finding.Range.StartLine-1]
		_, comment, _ := strings.Cut(line, "// ")
		if expected := want[comment]; expected == "" || finding.RuleID != expected {
			t.Errorf("unexpected finding %+v on %q", finding, line)
		}
		if finding.SymbolRange == nil || finding.SymbolRange.StartLine > finding.Range.StartLine || finding.Threshold != nil {
			t.Errorf("incorrect symbol range or threshold: %+v", finding)
		}
		if earlier, ok := previous[comment]; ok {
			if len(finding.Related) != 1 || finding.Related[0].Path != finding.Path ||
				!strings.Contains(lines[finding.Related[0].Range.StartLine-1], earlier) {
				t.Errorf("want related location containing %q, got %+v", earlier, finding.Related)
			}
		} else if len(finding.Related) != 0 {
			t.Errorf("unexpected related location: %+v", finding)
		}
		delete(want, comment)
	}
	if len(want) != 0 {
		t.Errorf("missing findings: %v", want)
	}
}

func TestStaticCSharpBranchPurityAndBoundaries(t *testing.T) {
	const source = `class Sample {
    bool Property => Get();
    void Getter() { if (Property) Use(1); else if (Property) Use(2); }
    void Called() { if (Get()) Use(1); else if (Get()) Use(2); }
    void Barrier(bool a) { if (a) Use(1); else if (Get()) Use(2); else if (a) Use(3); }
    void Reference(ref bool a) { if (a) Use(1); else if (a) Use(2); }
    void Alias(bool a) { ref bool alias = ref a; if (a) Use(1); else if (a) Use(2); }
    void Dynamic(dynamic a) { if (a == 1) Use(1); else if (a == 1) Use(2); }
    void Any(Comparable a) { if (a == 1) Use(1); else if (a == 1) Use(2); }
    void Captured(bool a) {
        Queue(() => a = true);
        if (a) Use(1); else if (a) Use(2);
    }
    void Scope(bool run) {
        if (run) { bool Property = Read(); Use(Property); }
        if (Property) Use(1); else if (Property) Use(2);
    }
    void Different(int value) { if (value > 1) Use(1); else if (value > 2) Use("Use(1)"); }
    int NoMatch(int value) {
        switch (value) {
            case 0:
            case 1: return 1;
            case 2: goto case 0;
            case 3: goto case 0;
            default: return 2;
        }
    }
    Action Callable(bool first, bool second) => first ?
        (() => Use(second ? 1 : 2)) :
        (() => Use(3));
}
`
	const script = `bool option = Read();
void Set() { option = true; }
Queue(Set);
if (option) Use(1);
else if (option) Use(2);
`
	result := pinnedCSharpBranches(t, map[string]string{"Seed.cs": "// fixture\n"}, map[string]string{"Sample.cs": source, "Sample.csx": script})
	if result.Status != Partial || len(result.Findings) != 0 || len(result.Coverage) != 2 {
		t.Fatalf("got status %s, coverage %v and findings %+v", result.Status, result.Coverage, result.Findings)
	}
	for _, file := range result.Coverage {
		for _, rule := range file.Rules {
			if rule.Status == "limited" && (rule.RuleID != DuplicateConditions || rule.Reason != "condition_stability_unproven") {
				t.Errorf("unexpected coverage in %s: %+v", file.Path, rule)
			}
		}
		if file.Status != "limited" || file.Reason != "condition_stability_unproven" {
			t.Errorf("expected a stability limitation in %s, got %+v", file.Path, file)
		}
	}
}

func pinnedCSharpBranches(t *testing.T, before, after map[string]string) Result {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	for name, source := range before {
		writeFixtureSource(t, filepath.Join(repo, name), source)
	}
	base := commitFixture(t, repo, "base")
	for name, source := range after {
		writeFixtureSource(t, filepath.Join(repo, name), source)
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
	for id, settings := range policy.Rules[CSharp] {
		switch id {
		case DuplicateConditions, IdenticalBranches, DuplicateSwitchCases, EmptyCatch, EmptyConditionalBlock, NestedTernaryOperator:
		default:
			settings.Enabled = false
		}
		policy.Rules[CSharp][id] = settings
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestStaticCSharpBranchReplacement(t *testing.T) {
	const before = `class Sample {
    int Compare(int n, int m, bool ready) {
        int a = n is > 0 ? (ready ? 1 : 2) : 3;
        int b = m is > 0 ? 1 : 3;
        int c = ready ? (n > 0 ? 1 : 2) : 3;
        return a + b + c;
    }
    int Choose(int n) => n switch {
        0 or 1 => 5,
        2 => 5,
        _ => 0,
    };
    int Section(int n) {
        switch (n) {
            case 0:
            case 1: return 5;
            case 2: return 5;
            default: return 0;
        }
    }
    int Terminal(int n) {
        switch (n) {
            case 0: try { return 7; } finally { Use(0); }
            case 1: try { return 8; } finally { Use(0); }
            default: return 0;
        }
    }
    void Catch() {
        try { Use(1); } catch (System.Exception) { }
        try { Use(2); } catch (System.Exception) { throw; }
    }
}
`
	after := strings.NewReplacer(
		"n is > 0 ? (ready ? 1 : 2) : 3", "n is > 0 ? 1 : 3",
		"m is > 0 ? 1 : 3", "m is > 0 ? (ready ? 1 : 2) : 3",
		"n > 0 ? 1 : 2", "n > 0 ? 1 : 9",
		"2 => 5", "3 => 5",
		"case 2: return 5;", "case 3: return 5;",
		"return 8; } finally", "return 7; } finally",
		"Use(1); } catch (System.Exception) { }", "Use(1); } catch (System.Exception) { throw; }",
		"Use(2); } catch (System.Exception) { throw; }", "Use(2); } catch (System.Exception) { }",
	).Replace(before)
	result := pinnedCSharpBranches(t, map[string]string{"Sample.cs": before}, map[string]string{"Sample.cs": after})
	if result.Status != Complete || len(result.Findings) != 5 {
		t.Fatalf("unexpected C# branch result: %s, coverage %+v, findings %+v", result.Status, result.Coverage, result.Findings)
	}
	for index, want := range []struct {
		rule          RuleID
		line, related int
	}{
		{NestedTernaryOperator, 4, 4},
		{DuplicateSwitchCases, 10, 9},
		{DuplicateSwitchCases, 17, 16},
		{DuplicateSwitchCases, 24, 23},
		{EmptyCatch, 30, 0},
	} {
		finding := result.Findings[index]
		var related int
		if len(finding.Related) != 0 {
			related = finding.Related[0].Range.StartLine
		}
		if finding.RuleID != want.rule || finding.Range.StartLine != want.line || related != want.related {
			t.Errorf("wrong branch replacement: %+v, want %+v", finding, want)
		}
	}
	if finding := result.Findings[0]; finding.Range.StartColumn != 29 || finding.Related[0].Range.StartColumn != 26 {
		t.Errorf("wrong relational ternary columns: %+v", finding)
	}
}

func TestCSharpInitializerBranches(t *testing.T) {
	const source = "class Sample { int field = true ? false ? 1 : 2 : 3; int Property { get; } = true ? true ? 4 : 5 : 6; }"
	result := pinnedStructuralResult(t, nil, map[string]string{"Sample.cs": source}, DefaultPolicy())
	assertOutsideBranches(t, result, map[RuleID]int{NestedTernaryOperator: 2})
}
