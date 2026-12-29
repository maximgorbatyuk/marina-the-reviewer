package staticanalysis

import (
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticRustUnitConstructorPatterns(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		want       int
	}{
		{"let", "struct Empty; fn count() { let keep = 1; let Empty = Empty; }", 1},
		{"tuple", "struct Empty; fn count() { let (Empty, value) = (Empty, 1); }", 1},
		{"loop", "struct Empty; fn count() { for Empty in [Empty] { let ordinary = 1; } }", 1},
		{"forward_module", "mod nested { fn count() { let Empty = Empty; } struct Empty; }", 0},
		{"sibling_module", "mod unrelated { struct Empty; } fn count() { let Empty = 1; }", 1},
		{"outer_module", "struct Empty; mod nested { fn count() { let Empty = 1; } }", 1},
		{"block", "fn count() { { struct Empty; let Empty = Empty; } { let Empty = 1; } }", 1},
		{"braced_struct", "struct Empty {} fn count() { let Empty = 1; }", 1},
		{"unrelated_import", "use remote::Item as Imported; fn count() { let ordinary = 1; }", 1},
		{"explicit_import_bindings", "use remote::*; fn count() { let mut direct = 1; let other @ _ = 2; }", 2},
		{"ordinary", "fn count() { let ordinary = 1; }", 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "case.rs", Content: tt.text}, ".rs")
			if err != nil || !out.complete || len(out.functions) != 1 {
				t.Fatalf("parse %s %v %+v", tt.name, err, out)
			}
			got, known := out.functions[0].values[MaxLocalVariables]
			if !known || got != tt.want {
				t.Errorf("got %d (known %t), want %d", got, known, tt.want)
			}
		})
	}
}

func TestStaticRustBreakReceiverChains(t *testing.T) {
	for _, tt := range []struct {
		name, text string
		want       int
	}{
		{"loop", "fn count() { (loop { break origin().first(); }).last(); }", 3},
		{"label", "fn count(flag: bool) { ('result: { if flag { break 'result origin().first(); } fallback() }).last(); }", 3},
		{"nested_other", "fn count() { (loop { loop { break origin().first(); }; break fallback(); }).last(); }", 2},
		{"outer_label", "fn count() { ('result: loop { loop { break 'result origin().first(); } }).last(); }", 3},
		{"shadowed_label", "fn count() { ('result: { let ignored = 'result: { break 'result origin().first(); }; break 'result fallback(); }).last(); }", 2},
		{"args", "fn count() { (loop { break outer(arg().one()); }).last(); }", 2},
		{"while_unrelated", "fn count() { (loop { while flag { origin().first(); break; } break fallback(); }).last(); }", 2},
		{"for_iterable", "fn count(flag: bool) { (loop { for _ in { if flag { break origin().first(); } [0] } {} break fallback(); }).last(); }", 3},
		{"for_iterable_label", "fn count(flag: bool) { ('result: loop { 'result: for _ in { if flag { break 'result origin().first(); } [0] } { break 'result; } break fallback(); }).last(); }", 3},
		{"for_unrelated", "fn count() { ('result: loop { 'result: for _ in [0] { origin().first(); break 'result; } break 'result fallback(); }).last(); }", 2},
		{"closure", "fn count() { (loop { let x = || { (loop { break origin().first(); }).last(); }; break fallback(); }).last(); }", 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			out, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "case.rs", Content: tt.text}, ".rs")
			if err != nil || !out.complete || len(out.functions) < 1 {
				t.Fatalf("parse %s %v %+v", tt.name, err, out)
			}
			got := out.functions[0].values[MaxCallChainLength]
			if got != tt.want {
				t.Errorf("got %d, want %d", got, tt.want)
			}
		})
	}
}

func TestStaticRustPinnedUnitConstructorAndBreakReceiver(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	path := filepath.Join(repo, "case.rs")
	writeFixtureSource(t, path, `struct Empty;
fn binds() { let keep = 1; }
fn chain() { make().last(); }
fn iterable(flag: bool) { make().last(); }
`)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, path, `struct Empty;
fn binds() { let keep = 1; let Empty = Empty; }
fn chain() { (loop { break make().first(); }).last(); }
fn iterable(flag: bool) { (loop { for _ in { if flag { break make().first(); } [0] } {} break make(); }).last(); }
`)
	head := commitFixture(t, repo, "head")
	snap, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	sel, err := Select(t.Context(), snap)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for rule, threshold := range map[RuleID]int{MaxLocalVariables: 1, MaxCallChainLength: 2} {
		r := policy.Rule(Rust, rule)
		r.Threshold = threshold
		policy.Rules[Rust][rule] = r
	}
	out, err := sel.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Findings) != 2 {
		t.Fatalf("want two call chain findings, got %s %+v", out.Status, out.Findings)
	}
	for _, finding := range out.Findings {
		if finding.RuleID != MaxCallChainLength || finding.Head == nil || *finding.Head != 3 {
			t.Errorf("want call chain length 3, got %+v", finding)
		}
	}
}

func TestStaticRustUnresolvedConstructorScope(t *testing.T) {
	for _, source := range []string{
		"use remote::Item; fn count() { let Item = Item; loop { break; } }",
		"use remote::{Item as Renamed}; fn count() { let Renamed = Renamed; loop { break; } }",
		"use remote::*; fn count() { let Item = Item; loop { break; } }",
		"#[cfg(test)] struct Item; fn count() { let Item = Item; loop { break; } }",
	} {
		out, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "case.rs", Content: source}, ".rs")
		if err != nil || !out.complete || len(out.functions) != 1 {
			t.Fatalf("parse failed: %v, %+v", err, out)
		}
		function := out.functions[0]
		if _, known := function.values[MaxLocalVariables]; known || function.ruleReasons[MaxLocalVariables] != "rust_pattern_bindings_unresolved" {
			t.Errorf("expected only the local binding measurement to be limited: %+v", function)
		}
		if got := function.values[MaxNestedLoops]; got != 1 {
			t.Errorf("nested loops = %d, want 1", got)
		}
	}
}
