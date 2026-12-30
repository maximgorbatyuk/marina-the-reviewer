package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticRustSemanticEvidence(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	write := func(name, source string) {
		writeFixtureSource(t, filepath.Join(repo, name), source)
	}
	write("proof.rs", "fn helper(_: i32) {}\n")
	base := commitFixture(t, repo, "base")
	write("proof.rs", `use self::helper as spare;
fn helper(_: i32) {}
fn proof(ready: bool) {
    let unused = 0;
    let mut count: i32 = 1;
    count = count;
    if ready == true {
        return;
    } else {
        helper(count);
    }
    return;
    helper(count);
}
`)
	write("safe.rs", `use self::helper as used;
fn helper(_: i32) {}
fn safe(ready: bool) -> i32 {
    let saved = 8;
    let capture = || saved;
    let result = if ready { return 1; } else { capture() };
    if ready { used(result); } else { used(0); }
    result
}
`)
	write("unknown.rs", `use external::Trait as Opaque;
fn unknown() {
    let from_macro = 1;
    opaque_macro!(from_macro);
    target.field = target.field;
    if external_value() == true { return; } else { side_effect(); }
    #[cfg(feature = "before")]
    return;
    side_effect();
}
`)
	write("shadow.rs", `struct Comparable;
impl PartialEq<bool> for Comparable { fn eq(&self, _: &bool) -> bool { false } }
fn shadowed() {
    let flag = true;
    if flag {}
    {
        const flag: Comparable = Comparable;
        if flag == true {}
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
	policy := DefaultPolicy()
	want := map[RuleID]int{
		UnusedImport: 1, UnusedVariable: 4, SelfAssignment: 6,
		RedundantBooleanComparison: 7, UnnecessaryElse: 9, UnreachableCode: 13,
	}
	for _, id := range RuleIDs() {
		setting := policy.Rules[Rust][id]
		_, setting.Enabled = want[id]
		policy.Rules[Rust][id] = setting
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Partial || len(report.Findings) != len(want) {
		t.Fatalf("unexpected Rust semantic report: %v %+v %+v", err, report.Findings, report.Coverage)
	}
	for _, finding := range report.Findings {
		if line := want[finding.RuleID]; finding.Path != "proof.rs" || line != finding.Range.StartLine || finding.Message == "" {
			t.Errorf("unexpected Rust semantic finding: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
	for _, file := range report.Coverage {
		if file.Path == "safe.rs" && file.Status == "limited" {
			t.Errorf("safe Rust control was limited: %+v", file)
		}
		if file.Path == "unknown.rs" {
			for _, rule := range file.Rules {
				if policy.Rule(Rust, rule.RuleID).Enabled && rule.Status != "limited" {
					t.Errorf("unproved Rust evidence must remain limited: %+v", rule)
				}
			}
		}
	}
}

func rustMetricsFixturePolicy() Policy {
	policy := DefaultPolicy()
	for _, id := range semanticRuleIDs() {
		setting := policy.Rule(Rust, id)
		setting.Enabled = false
		policy.Rules[Rust][id] = setting
	}
	return policy
}

func TestStaticRustSemanticPatternsAndOccurrences(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	write := func(name, source string) {
		writeFixtureSource(t, filepath.Join(repo, name), source)
	}
	write("patterns.rs", "fn keep() {}\n")
	write("changes.rs", `fn moved(flag: bool) -> u32 {
    let mut total = 7;
    if flag { total = total; } else { total += 1; }
    total
}
fn unused() {
    { let sample = 1; }
    { let sample = 2; let _ = sample; }
}
fn shifted() {
    { let never_read = 3; }
}
`)
	base := commitFixture(t, repo, "base")
	write("patterns.rs", `mod items {
    pub struct Tuple(pub u32);
    pub struct Named { pub data: u32 }
    pub const READY: u32 = 7;
}
use crate::items::{Tuple as Pair, Named, READY};
fn keep() {}
fn unpack(tuple: crate::items::Tuple, named: crate::items::Named) -> u32 {
    let Pair(first) = tuple;
    let Named { data } = named;
    match first {
        READY => data,
        _ => match tuple { Pair(other) => other },
    }
}
`)
	write("changes.rs", `fn moved(flag: bool) -> u32 {
    let mut total = 7;
    if flag { total += 1; } else { total = total; }
    total
}
fn unused() {
    { let sample = 1; let _ = sample; }
    { let sample = 2; }
}

fn shifted() {
    // Only the line number changed.
    { let never_read = 3; }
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
	policy := DefaultPolicy()
	for _, id := range RuleIDs() {
		setting := policy.Rule(Rust, id)
		setting.Enabled = id == UnusedImport || id == UnusedVariable || id == SelfAssignment
		policy.Rules[Rust][id] = setting
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || len(report.Findings) != 2 {
		t.Fatalf("expected only the two new occurrences, got %+v (%v)", report.Findings, err)
	}
	for i, expected := range []struct {
		id   RuleID
		line int
	}{{SelfAssignment, 3}, {UnusedVariable, 8}} {
		finding := report.Findings[i]
		if finding.Path != "changes.rs" || finding.RuleID != expected.id || finding.Range.StartLine != expected.line {
			t.Errorf("unexpected occurrence %+v, want %+v", finding, expected)
		}
	}
}
