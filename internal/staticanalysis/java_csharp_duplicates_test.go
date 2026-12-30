package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticManagedDuplicateLiterals(t *testing.T) {
	javaBase := `import java.util.List;
class Literals {
    String first = "prefixa";
    String lines = "top\n  inner\n";
    String blank = "";
    String commentOnly = "comment control";
    String pair = "test 😀";
`
	javaHead := javaBase + `    // "comment control"
    String translated = \u0022prefix\141\u0022;
    String text = """
        top
          inner
        """;
    String escapedPair = "test \uD83D\uDE00";
    String empty = "";
`
	csharpBase := `#r "reference.dll"
#load "loaded.csx"
#line 100 "physical.csx"
var first = "prefix\"";
var lines = "top\n  inner";
var escape = "test 😀\a";
var interpolate = "interpolation control";
var bytes = "bytes control";
var blank = "";
`
	csharpHead := csharpBase + `var verbatim = @"prefix""";
var raw = """
      top
        inner
      """;
var unicode = "test \uD83D\xDE00\x07";
var interpolated = $"interpolation control";
System.ReadOnlySpan<byte> ignored = """bytes control"""u8;
var referenced = "reference.dll";
var loaded = "loaded.csx";
var physical = "physical.csx";
var empty = @"";
`

	for _, tc := range []struct {
		language         Language
		path, base, head string
		want             map[int]int
	}{
		{Java, "Literals.java", javaBase + "}\n", javaHead + "}\n", map[int]int{9: 3, 10: 4, 14: 7}},
		{CSharp, "Literals.csx", csharpBase, csharpHead, map[int]int{10: 4, 11: 5, 15: 6}},
	} {
		t.Run(string(tc.language), func(t *testing.T) {
			const duplicate RuleID = "DUPLICATE_STRING_LITERALS"
			policy := DefaultPolicy()
			for id, setting := range policy.Rules[tc.language] {
				setting.Enabled = id == duplicate
				if setting.Enabled {
					setting.Threshold = 2
				}
				policy.Rules[tc.language][id] = setting
			}
			result := pinnedStructuralResult(t, map[string]string{tc.path: tc.base}, map[string]string{tc.path: tc.head}, policy)
			if result.Status != Complete || len(result.Findings) != len(tc.want) {
				t.Fatalf("got %s with %d findings, want %d: %+v", result.Status, len(result.Findings), len(tc.want), result.Coverage)
			}
			for _, finding := range result.Findings {
				line := finding.Range.StartLine
				related := tc.want[line]
				if finding.RuleID != duplicate || finding.Path != tc.path || related == 0 ||
					len(finding.Related) != 1 || finding.Related[0].Path != tc.path || finding.Related[0].Range.StartLine != related {
					t.Fatalf("unexpected literal evidence at line %d", line)
				}
				if tc.language == Java && line == 9 && (finding.Range.StartColumn != 25 || finding.Range.EndColumn != 47) {
					t.Fatalf("incorrect physical bounds for Unicode-escaped quotes: %+v", finding.Range)
				}
				if tc.language == CSharp && line == 11 && (finding.Range.EndLine != 14 || finding.Range.EndColumn != 10) {
					t.Fatalf("incorrect physical end of raw string: %+v", finding.Range)
				}
				delete(tc.want, line)
			}
		})
	}
}

func TestStaticManagedLiteralValues(t *testing.T) {
	const javaTextBlock = "\"\"\"\r\n        join\\\r\n        ed\\s\r\n        \r\n        \"\"\""
	const javaOctal = `"\777\377"`
	const javaSource = "class Example { String block = " + javaTextBlock + "; String octal = " + javaOctal + `;
    String template = STR."template";
    String embedded = STR."embedded \{ "inner" }";
}`
	const csharpVerbatim = "@\"preserve\r\nline\""
	const csharpRaw = "\"\"\"\r\n    apple\r\n  \r\n    berry\r\n      \r\n    \"\"\""
	const csharpSource = "class Example { string verbatim = " + csharpVerbatim + "; string raw = " + csharpRaw + `;
    string surrogate = "\uD800";
    string replacement = "\uFFFD";
    string interpolation = $"{("inside")}";
    System.ReadOnlySpan<byte> ByteString => "replacement"U8;
}`
	for _, tc := range []struct {
		name, source, reason string
		metrics              func(*testing.T) sourceMetrics
		want                 map[string]string
	}{
		{"Java", javaSource, "", func(t *testing.T) sourceMetrics { return readJavaMetrics(t, javaSource) }, map[string]string{
			javaTextBlock: "joined \n\n", javaOctal: "?7ÿ", `"inner"`: "inner",
		}},
		{"CSharp", csharpSource, "csharp_string_literal_unverified", func(t *testing.T) sourceMetrics {
			return readCSharpMetrics(t, "Example.cs", ".cs", csharpSource)
		}, map[string]string{
			csharpVerbatim: "preserve\r\nline", csharpRaw: "apple\r\n\r\nberry\r\n  ", `"\uFFFD"`: "�", `"inside"`: "inside",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			metrics := tc.metrics(t)
			if metrics.duplicateLiteralReason != tc.reason || len(metrics.duplicateLiterals) != len(tc.want) {
				t.Fatalf("got %d literal values with reason %q, want %d and %q", len(metrics.duplicateLiterals), metrics.duplicateLiteralReason, len(tc.want), tc.reason)
			}
			for _, literal := range metrics.duplicateLiterals {
				spelling := tc.source[literal.span.start:literal.span.end]
				if want, ok := tc.want[spelling]; !ok || literal.value != want {
					t.Fatalf("value for %q = %q, want %q", spelling, literal.value, want)
				}
				delete(tc.want, spelling)
			}
		})
	}
}

func TestStaticCSharpTopLevelDuplicateMethods(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "first.cs"), "System.Console.WriteLine(\"Hello\");\nclass A { int Original() => 3; }\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, filepath.Join(repo, "second.cs"), "System.Console.WriteLine(\"Hello\");\nclass B { int Copy() => 3; }\n")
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
		rule := policy.Rule(CSharp, id)
		rule.Enabled = id == DuplicateMethods
		policy.Rules[CSharp][id] = rule
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || len(report.Findings) != 1 {
		t.Fatalf("expected one actual copied method: %s %+v %v", report.Status, report.Findings, err)
	}
	finding := report.Findings[0]
	if finding.RuleID != DuplicateMethods || finding.Symbol != "Copy" || finding.Range.StartLine != 2 ||
		len(finding.Related) != 1 || finding.Related[0].Path != "first.cs" || finding.Related[0].Range.StartLine != 2 {
		t.Fatalf("unexpected evidence: %+v", finding)
	}
}
