package staticanalysis

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const rustStyleFixture = `//! TODO rustdoc.
#[doc = "TODO doc attribute."]
struct wrong_type { OkField: i32, width: [u8; 83] }
const bad_const: i32 = 89;
static valid_static: i32 = 90;
#[repr(i32)]
enum ValidType { Bad_variant = 87 }
trait External { fn ExternalMethod(&self); }
impl External for wrong_type { fn ExternalMethod(&self) {} }
impl wrong_type { fn OwnMethod(&self) {} }
#[unsafe(no_mangle)]
pub fn namedByOtherCode() {}
#[export_name = "external"]
pub fn chosenByOtherCode() {}
pub extern "C" fn AlsoExternal() {}
extern "C" { fn ForeignApi(); static foreign_static: i32; }
#[cfg(test)]
mod tests {
    #[test]
    fn test_data() { let fallback = 54; }
}
#[cfg(not(test))]
fn only_production() { let fallback = 55; }
#[cfg(feature = "different_layout")]
fn MaybeExtern() { let fallback = 56; }
#[derive(Clone)]
struct good_record;
fn run() {
    // TODO: exercise Rust.
    // let former = 42;
    /// let documented = 42;
    fn docs_example() {}
    let BadValue = -41i32;
    let (BadPair, _ignored) = (0x2A_u8, 4.3f32);
    let prose = "// TODO markup";
    let raw = r#"// TODO in raw"#;
    let const_value = const { 79 };
    let sizes = [0; 95];
    let array = [42, - 45, 53f32, 1e2f64, 0xff_f32];
    consume::<62>();
    match BadValue { -93 => consume(58), 0 => consume(59), n if n > 91 => consume(n), _ => () };
    /* FIXME: ordinary */
    /** TODO rustdoc. */
    fn docs_block() {}
}
`

func TestStaticRustConventionsEvidence(t *testing.T) {
	metrics, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "sample.rs", Content: rustStyleFixture}, ".rs")
	if err != nil || !metrics.complete {
		t.Fatalf("parse Rust fixture: %v, %q", err, metrics.reason)
	}
	names := map[string]styleNameKind{}
	for _, name := range metrics.style.names {
		names[name.name] = name.kind
		if got := rustStyleFixture[name.span.start:name.span.end]; got != name.name {
			t.Errorf("name position for %q = %q", name.name, got)
		}
	}
	for name, kind := range map[string]styleNameKind{
		"wrong_type": styleTypeName, "OkField": styleVariableName, "bad_const": styleConstantName,
		"Bad_variant": styleTypeName, "OwnMethod": styleMethodName, "BadValue": styleVariableName, "BadPair": styleVariableName,
		"good_record": styleTypeName,
	} {
		if actual, ok := names[name]; !ok || actual != kind {
			t.Errorf("expected %q to be a naming candidate, actual=%+v", name, names)
		}
	}
	for _, name := range []string{"namedByOtherCode", "chosenByOtherCode", "AlsoExternal", "ForeignApi", "foreign_static", "MaybeExtern"} {
		if _, ok := names[name]; ok {
			t.Errorf("externally defined or conditional name was considered: %q", name)
		}
	}
	countTraitName := 0
	for _, name := range metrics.style.names {
		if name.name == "ExternalMethod" {
			countTraitName++
		}
	}
	if countTraitName != 1 {
		t.Errorf("trait declaration should be checked, excluding implementation names, got %d", countTraitName)
	}

	var numbers []string
	for _, number := range metrics.style.numbers {
		numbers = append(numbers, number.value)
		if number.value == "-45" && rustStyleFixture[number.span.start:number.span.end] != "- 45" {
			t.Errorf("signed numeric span: %q", rustStyleFixture[number.span.start:number.span.end])
		}
	}
	slices.Sort(numbers)
	expected := []string{"-41", "-45", "0", "0x2A", "0xfff32", "1e2", "4.3", "42", "53", "55", "58", "59", "91"}
	slices.Sort(expected)
	if !slices.Equal(numbers, expected) {
		t.Errorf("numeric candidates = %v, want %v", numbers, expected)
	}

	var ordinary, documentation []string
	for _, comment := range metrics.style.comments {
		raw := strings.TrimRight(rustStyleFixture[comment.span.start:comment.span.end], "\r\n")
		if comment.documentation {
			documentation = append(documentation, raw)
		} else {
			ordinary = append(ordinary, raw)
		}
	}
	if !slices.Equal(ordinary, []string{"// TODO: exercise Rust.", "// let former = 42;", "/* FIXME: ordinary */"}) ||
		!slices.Equal(documentation, []string{"//! TODO rustdoc.", "/// let documented = 42;", "/** TODO rustdoc. */"}) {
		t.Errorf("comment tokens: ordinary=%q, documentation=%q", ordinary, documentation)
	}
}

func TestStaticRustConventionDelta(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "sample.rs")
	const before = `fn run(value: i32) -> i32 {
    // TODO preserve this note.
    return value;
}
`
	const after = `const MAX_RETRIES: u8 = 85;
/// Example: let stale = 17;
fn run(value: i32) -> i32 {
    // TODO preserve this note.
    // FIXME: add upstream validation.
    // let stale = value + 17;
    let BadValue = value + 42;
    let _example = "TODO let stale = 99;";
    return BadValue + 1;
}
`
	writeFixtureSource(t, path, before)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, after)
	head := commitFixture(t, repo, "head")
	result := duplicateFixtureResult(t, repo, base, head, Rust, styleRuleIDs()...)
	want := map[RuleID]int{TodoFixme: 5, CommentedOutCode: 6, NamingConvention: 7, MagicNumber: 7}
	if len(result.Findings) != len(want) {
		t.Fatalf("expected one new finding for each style check, got %+v", result.Findings)
	}
	for _, finding := range result.Findings {
		line, ok := want[finding.RuleID]
		if !ok || finding.Range.StartLine != line || finding.Language != Rust || finding.Path != "sample.rs" || finding.Severity != Info {
			t.Errorf("unexpected Rust style finding: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
}

func TestStaticRustMacroCommentEvidence(t *testing.T) {
	const before = "fn report() { println!(\"ready\"); }\n"
	const after = `fn report() {
    println!(/* TODO: improve formatting */ "FIXME: only text");
    println!(/* stale(); */ "ready");
}
`
	result := managedSemanticFixture(t, Rust, "sample.rs", before, after, func(id RuleID) bool {
		return id == TodoFixme || id == CommentedOutCode
	})
	if len(result.Findings) != 1 || result.Findings[0].RuleID != TodoFixme || result.Findings[0].Range.StartLine != 2 {
		t.Fatalf("expected only the lexical TODO: %+v", result.Findings)
	}
	for _, rule := range result.Coverage[0].Rules {
		switch rule.RuleID {
		case TodoFixme:
			if rule.Status != "violation" || rule.Reason != "" {
				t.Errorf("the TODO evidence is complete: %+v", rule)
			}
		case CommentedOutCode:
			if rule.Status != "limited" || rule.Reason == "" {
				t.Errorf("the macro's grammar is opaque: %+v", rule)
			}
		}
	}
}
