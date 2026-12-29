package staticanalysis

import (
	"slices"
	"strings"
	"testing"
)

func TestStaticManagedConventions(t *testing.T) {
	const (
		naming   RuleID = "NAMING_CONVENTION"
		magic    RuleID = "MAGIC_NUMBER"
		comment  RuleID = "COMMENTED_OUT_CODE"
		reminder RuleID = "TODO_FIXME"
	)
	javaBase := `class Managed {
    private static final int LIMIT = 97;
    int inspect(int input) {
        // TODO keep this existing reminder
        return input + 1;
    }
`
	javaHead := javaBase + `    /**
     * bad_local += 53;
     */
    int bad_method(int input) {
        final int known = 41;
        String message = "bad_local += 53; // FIXME in a string";
        int bad_local = input + 1;
        // bad_local += 53;
        // FIXME add a test
        // return the result when ready
        bad_local += 53;
        return bad_local + known + message.length();
    }
`
	csharpBase := `class Managed {
    private const int Limit = 97;
    int Inspect(int input) {
        // TODO keep this existing reminder
        return input + 1;
    }
`
	csharpHead := csharpBase + `    /// <example>
    /// bad_local += 53;
    /// </example>
    int bad_method(int input) {
        const int Known = 41;
        string message = "bad_local += 53; // FIXME in a string";
        int bad_local = input + 1;
        // bad_local += 53;
        // FIXME add a test
        // return the result when ready
        bad_local += 53;
        return bad_local + Known + message.Length;
    }
`
	for _, tc := range []struct {
		language         Language
		path, base, head string
	}{
		{Java, "Managed.java", javaBase + "}\n", javaHead + "}\n"},
		{CSharp, "Managed.cs", csharpBase + "}\n", csharpHead + "}\n"},
	} {
		t.Run(string(tc.language), func(t *testing.T) {
			want := map[int]map[RuleID]bool{
				10: {naming: true},
				13: {naming: true},
				14: {comment: true},
				15: {reminder: true},
				17: {magic: true},
			}
			enable := func(id RuleID) bool { return id == naming || id == magic || id == comment || id == reminder }
			result := managedSemanticFixture(t, tc.language, tc.path, tc.base, tc.head, enable)
			if len(result.Findings) != 5 {
				t.Fatalf("got %d findings, want five: %+v", len(result.Findings), result.Findings)
			}
			for _, finding := range result.Findings {
				line := finding.Range.StartLine
				if finding.Path != tc.path || !want[line][finding.RuleID] {
					t.Fatalf("unexpected convention evidence at line %d: %+v", line, finding)
				}
				delete(want[line], finding.RuleID)
				if finding.RuleID == reminder && finding.Severity != Info {
					t.Errorf("reminder severity: %s", finding.Severity)
				}
				if strings.Contains(finding.Message, "add a test") {
					t.Errorf("reminder message includes the source comment: %s", finding.Message)
				}
			}
		})
	}
}

func TestStaticManagedNamedFieldNumbers(t *testing.T) {
	for _, sample := range []struct {
		language   Language
		path, head string
	}{
		{Java, "Limits.java", "class Limits {\n private final int capacity = -(37);\n private final int streamed = create(41);\n}\n"},
		{CSharp, "Limits.cs", "class Limits {\n private static readonly int Capacity = -(37);\n private static readonly int Streamed = Create(41);\n}\n"},
	} {
		t.Run(string(sample.language), func(t *testing.T) {
			result := managedSemanticFixture(t, sample.language, sample.path, "class Limits {}\n", sample.head, func(id RuleID) bool { return id == MagicNumber })
			if len(result.Findings) != 1 || result.Findings[0].RuleID != MagicNumber || result.Findings[0].Range.StartLine != 3 {
				t.Fatalf("only the argument in the call should be a magic number: %+v", result.Findings)
			}
		})
	}
}

func TestStaticCSharpXunitMethodNames(t *testing.T) {
	const source = `using Xunit;
class Limits {
    [Fact] public void ReadLimit_ReturnsValue() {}
    [global::Xunit.TheoryAttribute] public void ReadLimit_404_ReturnsStatus() {}
    [Fact] public void readLimit_ReturnsValue() {}
    [Fact] public void ReadLimit__ReturnsValue() {}
    [Other.Fact] public void ReadLimit_UnknownAttribute() {}
    [return: Fact] public int ReadLimit_ReturnTarget() => 0;
    public void ReadLimit_MissingAttribute() {}
}
`
	for _, sample := range []struct {
		path, code string
		want       []int
	}{
		{"LimitsTests.cs", source, []int{5, 6, 7, 8, 9}},
		{"Limits.cs", source, []int{3, 4, 5, 6, 7, 8, 9}},
		{"UnrelatedTests.cs", strings.Replace(source, "using Xunit;", "", 1), []int{3, 5, 6, 7, 8, 9}},
		{"AliasedTests.cs", strings.Replace(source, "using Xunit;", "using Xunit; using Fact = Other.FactAttribute;", 1), []int{3, 5, 6, 7, 8, 9}},
		{"NamespacedTests.cs", strings.Replace(source, "using Xunit;", "namespace Probe { using Xunit;", 1) + "}\n", []int{5, 6, 7, 8, 9}},
	} {
		t.Run(sample.path, func(t *testing.T) {
			result := managedSemanticFixture(t, CSharp, sample.path, "class Limits {}\n", sample.code, func(id RuleID) bool { return id == NamingConvention })
			var lines []int
			for _, finding := range result.Findings {
				lines = append(lines, finding.Range.StartLine)
			}
			if result.Status != Complete || !slices.Equal(lines, sample.want) {
				t.Fatalf("naming lines = %v, want %v (%s)", lines, sample.want, result.Status)
			}
		})
	}
}

func TestStaticManagedStyleFacts(t *testing.T) {
	const javaSource = `import java.util./* FIXME import details */ List;
@interface Hint { int limit() default 55; }
interface Foreign { int external_name(); }
class Probe implements Foreign {
    private static final int LIMIT = 39;
    private static final int bad_constant = (byte) 42;
    static final Object POSSIBLY_MUTABLE = create(66);
    @java.lang.Override public int external_name() { return -0xFFFFFFFF; }
    native int native_name();
    @Hint(limit = 63)
    private long \u0062ad_method() {
        final int value = 73;
        final int computed = create(61);
        int bad_local = - /* argument */ 71;
        String literal = "// TODO in a string";
        \u002f\u002f \u0054ODO actual
        /// documented example
        return 015L;
    }
}
`
	const csharpSource = `interface IForeign { int external_name(); }
class Probe : IForeign {
    public const int Limit = 39;
    public const int bad_constant = 42;
    int IForeign.external_name() => 43;
    public int external_name() => 73;
    public override string other_name() => "valid";
    private extern static int native_name(int parameter);
    [Hint(63)]
    private int @class(int argument = 79) {
        const int Known = 41;
        var bad_local = - /* argument */ 71L;
        var (tuple_name, _) = GetPair();
        decimal ratio = 2.4M;
        string literal = "// TODO in a string";
        // TODO actual
        /// documented example
        return 13;
    }
}
`
	for _, tc := range []struct {
		name, source string
		metrics      func(*testing.T) sourceMetrics
		wantNames    map[string]styleNameKind
		wantNumbers  map[string]string
		commentText  string
	}{
		{"java", javaSource, func(t *testing.T) sourceMetrics { return readJavaMetrics(t, javaSource) },
			map[string]styleNameKind{`\u0062ad_method`: styleMethodName, "bad_local": styleVariableName, "bad_constant": styleConstantName},
			map[string]string{"66": "66", "-0xFFFFFFFF": "1", "61": "61", "- /* argument */ 71": "-71", "015L": "13"},
			`\u002f\u002f \u0054ODO actual`},
		{"csharp", csharpSource, func(t *testing.T) sourceMetrics { return readCSharpMetrics(t, "Probe.cs", ".cs", csharpSource) },
			map[string]styleNameKind{"@class": styleMethodName, "bad_local": styleVariableName, "bad_constant": styleConstantName, "tuple_name": styleVariableName},
			map[string]string{"43": "43", "73": "73", "- /* argument */ 71L": "-71", "2.4M": "2.4", "13": "13"},
			"// TODO actual"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := tc.metrics(t).style
			if len(result.reasons) != 0 {
				t.Fatalf("unexpected style limitations: %+v", result.reasons)
			}
			for _, fact := range result.names {
				spelling := tc.source[fact.span.start:fact.span.end]
				// The interface declaration owns this name. Its implementations must not emit a second naming fact.
				if fact.name == "native_name" || fact.name == "other_name" || fact.name == "external_name" && fact.span.start > strings.Index(tc.source, "class Probe") {
					t.Errorf("found a required external name: %+v", fact)
				}
				if kind, ok := tc.wantNames[spelling]; ok {
					if fact.kind != kind {
						t.Errorf("role of %q = %d, want %d", spelling, fact.kind, kind)
					}
					delete(tc.wantNames, spelling)
				}
			}
			if len(tc.wantNames) != 0 {
				t.Errorf("missing declaration facts: %v", tc.wantNames)
			}
			if len(result.numbers) != len(tc.wantNumbers) {
				t.Errorf("found %d numbers, want %d: %+v", len(result.numbers), len(tc.wantNumbers), result.numbers)
			}
			for _, fact := range result.numbers {
				spelling := tc.source[fact.span.start:fact.span.end]
				if want, ok := tc.wantNumbers[spelling]; !ok || want != fact.value {
					t.Errorf("unexpected numeric evidence %q = %q", spelling, fact.value)
				}
				delete(tc.wantNumbers, spelling)
			}
			if len(tc.wantNumbers) != 0 {
				t.Errorf("missing numeric facts: %v", tc.wantNumbers)
			}
			documentation, actual := false, false
			for _, fact := range result.comments {
				spelling := tc.source[fact.span.start:fact.span.end]
				switch spelling {
				case tc.commentText:
					if fact.documentation || tc.name == "java" && fact.text != "// TODO actual" {
						t.Errorf("incorrect translated comment evidence: %+v", fact)
					}
					actual = true
				case "/// documented example":
					documentation = fact.documentation
				case "/* argument */", "/* FIXME import details */":
				default:
					t.Errorf("unexpected comment fact: %q", spelling)
				}
			}
			if !actual || !documentation {
				t.Errorf("missing comment facts: %+v", result.comments)
			}
		})
	}
}

func TestStaticManagedMagicNumberTestData(t *testing.T) {
	for _, tc := range []struct {
		language               Language
		filename, testFilename string
	}{
		{Java, "Probe.java", "ProbeTest.java"},
		{CSharp, "Probe.cs", "ProbeTests.cs"},
	} {
		t.Run(string(tc.language), func(t *testing.T) {
			base := "class Probe { int evaluate() { return 1; } }\n"
			head := strings.Replace(base, "return 1", "return 479", 1)
			enable := func(id RuleID) bool { return id == "MAGIC_NUMBER" }
			source := managedSemanticFixture(t, tc.language, tc.filename, base, head, enable)
			if len(source.Findings) != 1 || source.Findings[0].RuleID != "MAGIC_NUMBER" {
				t.Fatalf("ordinary source must report the new number: %+v", source.Findings)
			}
			test := managedSemanticFixture(t, tc.language, tc.testFilename, base, head, enable)
			if len(test.Findings) != 0 {
				t.Errorf("test data must be exempt: %+v", test.Findings)
			}
		})
	}
}
