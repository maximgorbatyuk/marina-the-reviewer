package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticGoRustDuplicateLiterals(t *testing.T) {
	goBase := "package fixture\nimport alias \"fmt\"\nvar original = \"alpha!\"\nvar imported = alias.Sprint(1)\nvar empty = \"\"\nvar lines = \"left\\nright\"\n// \"alpha!\"\n"
	goHead := goBase + "var next = \"alpha\\u0021\"\nvar different = \"Alpha!\"\nvar blank = \"\"\nvar raw = `left\r\nright`\nvar importText = \"fmt\"\n"
	rustBase := "const ORIGINAL: &str = \"alpha!\";\nconst EMPTY: &str = \"\";\n\nconst CONTENT: &str = include_str!(\"module.txt\");\n"
	rustHead := rustBase + "#[doc = \"alpha!\"]\nconst NEXT: &str = r##\"alpha!\"##;\nconst DIFFERENT: &str = \"Alpha!\";\nconst BLANK: &str = r\"\";\n// \"alpha!\"\nconst BYTES: &[u8] = b\"alpha!\";\nconst C_TEXT: &CStr = cr#\"alpha!\"#;\nconst PATH: &str = \"module.txt\";\n"
	for _, tc := range []struct {
		language         Language
		file, base, head string
		want             map[int]int
	}{
		{Go, "literals.go", goBase, goHead, map[int]int{8: 3, 11: 6}},
		{Rust, "literals.rs", rustBase, rustHead, map[int]int{6: 1}},
	} {
		t.Run(string(tc.language), func(t *testing.T) {
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			file := filepath.Join(repo, tc.file)
			writeFixtureSource(t, file, tc.base)
			base := commitFixture(t, repo, "base")
			writeFixtureSource(t, file, tc.head)
			head := commitFixture(t, repo, "head")
			snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
			if err != nil {
				t.Fatal(err)
			}
			selection, err := Select(t.Context(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			const duplicate RuleID = "DUPLICATE_STRING_LITERALS"
			policy := DefaultPolicy()
			policy.MinDuplicateStringLength[tc.language] = 0
			for _, id := range RuleIDs() {
				setting := policy.Rule(tc.language, id)
				setting.Enabled = id == duplicate
				if setting.Enabled {
					setting.Threshold = 2
				}
				policy.Rules[tc.language][id] = setting
			}
			result, err := selection.Analyze(t.Context(), policy)
			if err != nil {
				t.Fatal(err)
			}
			if result.Status != Complete || len(result.Findings) != len(tc.want) {
				t.Fatalf("got %s with %d findings, want %d", result.Status, len(result.Findings), len(tc.want))
			}
			seen := map[int]bool{}
			for _, issue := range result.Findings {
				line := issue.Range.StartLine
				related := tc.want[line]
				if issue.RuleID != duplicate || issue.Path != tc.file || seen[line] || related == 0 ||
					len(issue.Related) != 1 || issue.Related[0].Path != tc.file || issue.Related[0].Range.StartLine != related {
					t.Fatalf("unexpected literal evidence at line %d", line)
				}
				seen[line] = true
				if tc.language == Go && line == 11 && (issue.Range.EndLine != 12 || issue.Range.EndColumn != 7) {
					t.Fatalf("wrong physical end of raw string: %+v", issue.Range)
				}
			}
		})
	}
}

func TestRustStringLiteralValue(t *testing.T) {
	for _, tc := range []struct {
		name, spelling, value string
		ok                    bool
	}{
		{"text escapes", `"\x41\u{1_F60A}\t\0\r\n\'\"\\"`, "A😊\t\x00\r\n'\"\\", true},
		{"escaped newline", "\"left\\\r\n \t\n世界\"", "left世界", true},
		{"raw delimiters", `r##"a"#b\n"##`, `a"#b\n`, true},
		{"raw CRLF", "r\"left\r\nright\"", "left\nright", true},
		{"empty", `r#""#`, "", true},
		{"unicode surrogate", `"\u{D800}"`, "", false},
		{"unicode leading underscore", `"\u{_43}"`, "", false},
		{"byte escape outside ASCII", `"\x80"`, "", false},
		{"bare carriage return", "\"left\rright\"", "", false},
		{"mismatched raw delimiter", `r##"text"#`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value, ok := rustStringLiteralValue(tc.spelling)
			if ok != tc.ok || value != tc.value {
				t.Fatal("unexpected literal decoding")
			}
		})
	}
}

func TestStaticRustDuplicateMacroCoverage(t *testing.T) {
	tests := []struct {
		name, source, reason string
	}{
		{"included source", "const TEXT: &str = include_str!(\"package.txt\");", ""},
		{"nested path", "const TEXT: &str = ::core::include_str!(concat!(\"dir/\", \"package.txt\"));", ""},
		{"formatting expansion", "fn log() { ::std::println!(\"repeat value\"); }", "rust_macro_string_unverified"},
		{"nested token tree", "fn log() { outer!(inner!(\"repeat value\")); }", "rust_macro_string_unverified"},
		{"macro definition", "macro_rules! welcome { () => {\"repeat value\"}; }", "rust_macro_string_unverified"},
		{"shadowed include", "macro_rules! include_str { ($x:literal) => { $x }; } const TEXT: &str = include_str!(\"repeat value\");", "rust_macro_string_unverified"},
		{"byte string", "fn log() { outer!(b\"not a string\"); }", ""},
		{"comments and attributes", "#[doc = \"comment\"] fn log() { outer!(/* \"comment\" */ 42); }", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			metrics, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "sample.rs", Content: tc.source}, ".rs")
			if err != nil || !metrics.complete || len(metrics.duplicateLiterals) != 0 || metrics.duplicateLiteralReason != tc.reason {
				t.Fatalf("unexpected macro coverage: %s %s %v", metrics.reason, metrics.duplicateLiteralReason, err)
			}
		})
	}
}
