package staticanalysis

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticJavaMetricDiff(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	sample := filepath.Join(repo, "Sample.java")
	writeFixtureSource(t, sample, `package fixture;

class Sample {
    boolean test(boolean a) {
        return a;
    }
    int test(int value) { return value; }
}
`)
	const move = `class Carrier {
    boolean move(boolean a, boolean b) {
        if (a && b) return true;
        return false;
    }
}
`
	original := filepath.Join(repo, "Original.java")
	const originalClass = "package fixture;\nclass Original {}\n"
	writeFixtureSource(t, original, originalClass+move)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, sample, `package fixture;

class Sample {
    boolean test(boolean a, boolean b, boolean c) {
        if ((a && b) || c) {
            for (int i = 0; i < 1; i++) {
                if (c) return true;
            }
        }
        return false;
    }
    int test(int value) { return value; }
}
`)
	writeFixtureSource(t, original, originalClass)
	writeFixtureSource(t, filepath.Join(repo, "Destination.java"), "package fixture;\n"+move)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	want := map[RuleID]struct{ threshold, base, head int }{
		MaxFileLines: {7, 7, 12}, MaxFunctionLines: {4, 3, 8}, MaxParameters: {1, 1, 3},
		MaxCyclomaticComplexity: {2, 1, 6}, MaxNestingDepth: {1, 0, 3}, MaxBooleanOperators: {1, 0, 2}, MaxBooleanParameters: {1, 1, 3},
	}
	policy := DefaultPolicy()
	for id, values := range want {
		setting := policy.Rules[Java][id]
		setting.Threshold = values.threshold
		policy.Rules[Java][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != Complete || len(result.Findings) != len(want) {
		t.Fatalf("expected seven Java regressions and no finding for the move, got %s: %+v", result.Status, result.Findings)
	}
	for _, finding := range result.Findings {
		values, ok := want[finding.RuleID]
		if !ok || finding.Language != Java || finding.Path != "Sample.java" || finding.Base == nil || *finding.Base != values.base || finding.Head == nil || *finding.Head != values.head {
			t.Fatalf("unexpected Java finding: %+v", finding)
		}
		if finding.RuleID != MaxFileLines && (finding.Symbol != "test" || finding.DeclaringType != "Sample" || finding.Range.StartLine != 4 || finding.Range.StartColumn != 5) {
			t.Fatalf("incorrect Java declaration or source range: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
}

func TestStaticJavaMetrics(t *testing.T) {
	const source = `package café . example;
record Ledger(int low, long high) {
    Ledger {
        if (low < 0) throw new IllegalArgumentException();
    }
    Ledger(int low) { this(low, 0L); }
    boolean same(boolean a, boolean b, boolean c, boolean d) {
        // A comment with if, else, &&, and ||.
        String note = """
            if (a && b) { continue; }
            // This is literal content.
            """;
        return test(a && b, c && d) && (a && c) || (b || d);
    }
    boolean run(boolean a, boolean b, boolean c, boolean d) {
        Runnable task = () -> {
            if (a && b) {
                while (c || d) { break; }
            }
        };
        if (a) {
            if (b) return true;
        } else if (c) {
            return d ? a : b;
        }
        try {
            return switch (a ? 1 : 0) {
                case 1 -> b && c;
                default -> d;
            };
        } catch (RuntimeException ex) {
            return a && (b || c);
        }
    }
    boolean test(boolean one, boolean two) { return one && two; }
    class Inner {
        int loop() { int n = 0; do { n++; } while (n < 2); return n; }
    }
}
`
	result := readJavaMetrics(t, source)
	if result.packageName != "café.example" || result.codeLines != 38 {
		t.Fatalf("unexpected Java package or significant lines: %q, %d", result.packageName, result.codeLines)
	}
	// Try and catch share a nesting level. A switch's default is not an additional decision.
	want := map[string][5]int{
		"Ledger.Ledger/2": {2, 1, 0, 3, 3}, "Ledger.Ledger/1": {1, 0, 0, 1, 6},
		"Ledger.same/4": {7, 0, 4, 7, 7}, "Ledger.run/4": {11, 3, 2, 20, 15},
		"Ledger.lambda/0": {5, 2, 1, 5, 16}, "Ledger.test/2": {2, 0, 1, 1, 35},
		"Ledger.Inner.loop/0": {2, 1, 0, 1, 37},
	}
	if len(result.functions) != len(want) {
		t.Fatalf("expected only implemented declarations and the lambda: %+v", result.functions)
	}
	for _, fn := range result.functions {
		key := fn.owner + "." + fn.name + "/" + strconv.Itoa(fn.values[MaxParameters])
		values := [5]int{fn.values[MaxCyclomaticComplexity], fn.values[MaxNestingDepth], fn.values[MaxBooleanOperators], fn.values[MaxFunctionLines], fn.position.StartLine}
		if expected, ok := want[key]; !ok || expected != values || fn.fingerprint == "" {
			t.Errorf("%s = %v, want %v, function=%+v", key, values, expected, fn)
		}
		delete(want, key)
	}
}

func TestStaticJavaBranchAndCallableBoundaries(t *testing.T) {
	result := readJavaMetrics(t, `class Boundaries {
    int guarded(Object input, boolean a, boolean b, boolean c, boolean d) {
        try {
            return switch (input) {
                case String value when a && b -> a || (c && d) ? 1 : 2;
                default -> 0;
            };
        } catch (RuntimeException ex) {
            return joined(a && b, c || d) ? 3 : 4;
        }
    }
    boolean joined(boolean a, boolean b) { return a || b; }
    Runnable create(boolean a, boolean b) {
        return new Runnable() {
            public void run() { if (a && b) return; }
        };
    }
}
`)
	want := map[string][3]int{
		"Boundaries.guarded": {11, 3, 2}, "Boundaries.joined": {2, 0, 1},
		"Boundaries.create": {1, 0, 0}, "Boundaries.anonymous.run": {3, 1, 1},
	}
	if len(result.functions) != len(want) {
		t.Fatalf("unexpected number of Java callable bodies: %+v", result.functions)
	}
	for _, fn := range result.functions {
		key := fn.owner + "." + fn.name
		got := [3]int{fn.values[MaxCyclomaticComplexity], fn.values[MaxNestingDepth], fn.values[MaxBooleanOperators]}
		if expected, ok := want[key]; !ok || expected != got {
			t.Errorf("%s: got %v, want %v", key, got, expected)
		}
		delete(want, key)
	}
}

func TestStaticJavaSignatures(t *testing.T) {
	before := readJavaMetrics(t, `class Overload {
    void run(Overload this, int values[]) {}
    void run(String... more) {}
}
`)
	after := readJavaMetrics(t, `class Overload {
    void run(int[] renamed) {}
    void run(String[] more) {}
}
`)
	if len(before.functions) != 2 || len(after.functions) != 2 || before.functions[0].signature == before.functions[1].signature {
		t.Fatalf("overload identity missing: %+v", before.functions)
	}
	for i, fn := range before.functions {
		if fn.values[MaxParameters] != 1 || fn.signature != after.functions[i].signature {
			t.Errorf("parameter spelling or receiver changed the signature: %+v, %+v", fn, after.functions[i])
		}
	}
	declarations := readJavaMetrics(t, `interface Example {
    int skipped(int a, int b);
    default boolean active(boolean value) { return value; }
}
`)
	if len(declarations.functions) != 1 || declarations.functions[0].name != "active" {
		t.Fatalf("unexpected abstract declaration metrics: %+v", declarations.functions)
	}
}

func TestStaticJavaUnicodeRanges(t *testing.T) {
	for _, lineBreak := range []string{`\u000a`, `\uu000d`, "\r"} {
		t.Run(strconv.Quote(lineBreak), func(t *testing.T) {
			const escapedName = `caf\u00e9`
			prefix := "class Unicode {\n    boolean " + escapedName + "(boolean yes) {\n"
			end := " return false;\n    }\n}\n"
			plain := readJavaMetrics(t, prefix+"        if (yes) return true;"+end)
			escaped := readJavaMetrics(t, prefix+"        // Hidden without Java translation. "+lineBreak+`\u0069f (yes) return true;`+end)
			if len(escaped.functions) != 1 || len(plain.functions) != 1 {
				t.Fatalf("unexpected escaped declarations: %+v", escaped.functions)
			}
			got := escaped.functions[0]
			wantRange := Range{StartLine: 2, StartColumn: 5, EndLine: 4, EndColumn: 6}
			if got.position != wantRange || got.name != "café" || got.values[MaxCyclomaticComplexity] != 2 || got.values[MaxFunctionLines] != 3 || got.fingerprint != plain.functions[0].fingerprint {
				t.Fatalf("escaped tokens changed physical positions, metrics, or body identity: %+v", got)
			}
		})
	}
	plainText := readJavaMetrics(t, "class Unicode {\n    void f() {\n        // no branch here "+`\\u000a if (true) return;`+"\n    }\n}\n")
	if len(plainText.functions) != 1 || plainText.functions[0].values[MaxCyclomaticComplexity] != 1 {
		t.Fatalf("ineligible backslash introduced a branch: %+v", plainText.functions)
	}
}

func TestJavaLexicalTranslation(t *testing.T) {
	for _, tc := range []struct{ raw, translated string }{
		{`\u005cu006e`, `\u006e`}, {`\u005c\u006e`, `\n`}, {`\\\u006e`, `\\n`}, {`\\u006e`, `\\u006e`},
		{`\uD835\uDC9C`, "𝒜"}, {`\uu000d` + "\n", "\r\n"}, {"\r" + `\u000a`, "\r\n"},
	} {
		input, ok := translateJavaSource(t.Context(), tc.raw)
		if !ok || string(input.data) != tc.translated || input.originalOffset(len(input.data)) != len(tc.raw) {
			t.Errorf("translation %q = %q, want %q", tc.raw, input.data, tc.translated)
		}
	}
}

func TestJavaUnicodeNullInLiterals(t *testing.T) {
	const source = `class Example {
    String a = "x\u0000y";
    String b = "x\0y";
    char c = '\u0000';
    int method() { return 7; }
}`
	result := readJavaMetrics(t, source)
	if len(result.duplicateLiterals) != 2 {
		t.Fatalf("expected two strings, got %+v", result.duplicateLiterals)
	}
	for _, literal := range result.duplicateLiterals {
		if literal.value != "x\x00y" {
			t.Errorf("unexpected decoded value %q", literal.value)
		}
		raw := source[literal.span.start:literal.span.end]
		if raw != `"x\u0000y"` && raw != `"x\0y"` {
			t.Errorf("unexpected original range %q", raw)
		}
	}
	for _, token := range result.duplicateTokens {
		if token.spelling == "'\x00'" {
			if raw := source[token.start:token.end]; raw != `'\u0000'` {
				t.Errorf("unexpected original character range %q", raw)
			}
			return
		}
	}
	t.Fatal("missing translated character token")
}

func TestStaticJavaCoverageLimits(t *testing.T) {
	for _, tc := range []struct{ source, reason string }{
		{"class Broken { void test() { int x = ; } }", "syntax_incomplete"},
		{`class Broken { /* \u000 */ }`, "java_unicode_incomplete"},
		{`class Broken { /* \uD800 */ }`, "java_unicode_incomplete"},
		{`class Broken { int \u0000 value; }`, "syntax_incomplete"},
		{strings.Repeat("x", maxTreeSourceBytes+1), "structural_source_limit"},
	} {
		result, err := parseJavaMetrics(t.Context(), &review.SourceSnapshot{Path: "Broken.java", Content: tc.source}, ".java")
		if err != nil || result.complete || result.reason != tc.reason || len(result.functions) != 0 {
			t.Errorf("Java coverage limitation %q: %+v (%v)", tc.reason, result, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := parseJavaMetrics(ctx, &review.SourceSnapshot{Path: "Empty.java"}, ".java"); !errors.Is(err, context.Canceled) {
		t.Errorf("expected canceled parse, got %v", err)
	}
}

func readJavaMetrics(t *testing.T, source string) sourceMetrics {
	t.Helper()
	result, err := parseJavaMetrics(t.Context(), &review.SourceSnapshot{Path: "Example.java", Content: source}, ".java")
	if err != nil || !result.complete {
		t.Fatalf("could not measure valid Java: %s (%v)", result.reason, err)
	}
	return result
}
