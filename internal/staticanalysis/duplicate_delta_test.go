package staticanalysis

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticDuplicateDelta(t *testing.T) {
	const origin = "package p\nfunc origin() int { return 9 }\n"
	const literal = "\"arrival marker\""
	const mover = "func move() {\n\tsink(" + literal + ")\n\tsink(" + literal + ")\n}\n"
	var repeated strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&repeated, "\tn += %d\n", i)
	}
	block := repeated.String()
	for _, test := range []struct {
		name          string
		before, after map[string]string
		rule          RuleID
		minimum       int
		wantPath      string
		wantLine      int
	}{
		{
			name:   "rename preserves a repeated body",
			before: map[string]string{"origin.go": origin, "edited.go": "package p\nfunc old() int { return 9 }\n"},
			after:  map[string]string{"edited.go": "package p\nfunc renamed() int { return 9 }\n"},
			rule:   DuplicateMethods,
		},
		{
			name: "edited original cannot prove a move",
			before: map[string]string{
				"one/origin.go": origin,
				"one/stays.go":  "package p\nfunc original() int { return 9 }\n",
				"two/edited.go": "package two\nvar number = 0\n",
			},
			after: map[string]string{
				"one/stays.go":  "package p\nfunc original() int { return 8 }\n",
				"two/edited.go": "package two\nvar number = 0\nfunc original() int { return 9 }\n",
			},
			rule: DuplicateMethods, wantPath: "two/edited.go", wantLine: 3,
		},
		{
			name:     "threshold applies to new occurrences",
			before:   map[string]string{"values.go": "package p\nvar first = " + literal + "\nvar second = " + literal + "\n"},
			after:    map[string]string{"values.go": "package p\nvar first = " + literal + "\nvar second = " + literal + "\nvar third = " + literal + "\n"},
			rule:     DuplicateStringLiterals,
			minimum:  3,
			wantPath: "values.go", wantLine: 4,
		},
		{
			name: "comment edits preserve top-level occurrences",
			before: map[string]string{"values.go": "package p\nfunc create(s string) string { return s }\n" +
				"var first = create(" + literal + ") // previous first\nvar second = create(" + literal + ") // previous second\n"},
			after: map[string]string{"values.go": "package p\nfunc create(s string) string { return s }\n" +
				"var first = create(" + literal + ") // revised first\nvar second = create(" + literal + ") // revised second\n"},
			rule: DuplicateStringLiterals,
		},
		{
			name: "new declaration replaces one repeat",
			before: map[string]string{"values.go": "package p\nfunc create(s string) string { return s }\n" +
				"var first = create(" + literal + ")\nvar second = create(" + literal + ")\n"},
			after: map[string]string{"values.go": "package p\nfunc create(s string) string { return s }\n" +
				"var first = create(" + literal + ")\nvar second = create(\"new value\")\nvar third = create(" + literal + ")\n"},
			rule: DuplicateStringLiterals, wantPath: "values.go", wantLine: 5,
		},
		{
			name: "move preserves multiple literals",
			before: map[string]string{
				"old.go": "package p\nvar previous = 1\n" + mover,
				"new.go": "package p\nvar next = 2\n",
			},
			after: map[string]string{"old.go": "package p\nvar previous = 1\n", "new.go": "package p\nvar next = 2\n" + mover},
			rule:  DuplicateStringLiterals,
		},
		{
			name: "replacement block belongs to a new callable",
			before: map[string]string{
				"origin.go": "package p\nfunc origin(n int) int {\n" + block + "\treturn n\n}\n",
				"edited.go": "package p\nfunc existing(n int) int {\n" + block + "\treturn n * 2\n}\n",
			},
			after: map[string]string{
				"edited.go": "package p\nfunc existing(n int) int { return 0 }\nfunc another(n int) int {\n" + block + "\treturn n * 3\n}\n",
			},
			rule: DuplicateCodeBlocks, wantPath: "edited.go", wantLine: 4,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			assertDuplicateDelta(t, test.before, test.after, test.rule, test.minimum, test.wantPath, test.wantLine, Complete)
		})
	}
}

func TestStaticDuplicateOpaqueBase(t *testing.T) {
	const mover = "func move() string { return \"arrival marker\" }\n"
	before := map[string]string{
		"origin.go": "package p\nfunc original() string { return \"arrival marker\" }\n",
		"opaque.go": "package p\n" + mover + "func broken(\n",
	}
	after := map[string]string{"opaque.go": "package p\nfunc repair() {}\n", "moved.go": "package p\n" + mover}
	for _, rule := range []RuleID{DuplicateMethods, DuplicateStringLiterals} {
		t.Run(string(rule), func(t *testing.T) {
			assertDuplicateDelta(t, before, after, rule, 0, "", 0, Partial)
		})
	}
	t.Run("proven change", func(t *testing.T) {
		base := map[string]string{
			"origin.go": "package p\nfunc original() int { return 9 }\n",
			"edited.go": "package p\nfunc edited() int { return 8 }\n",
			"opaque.go": before["opaque.go"],
		}
		next := map[string]string{
			"edited.go": "package p\nfunc edited() int { return 9 }\n",
			"opaque.go": after["opaque.go"],
		}
		assertDuplicateDelta(t, base, next, DuplicateMethods, 0, "edited.go", 2, Partial)
	})
	t.Run("unchanged opaque file", func(t *testing.T) {
		next := map[string]string{"copied.go": "package p\nfunc copied() string { return \"arrival marker\" }\n"}
		assertDuplicateDelta(t, before, next, DuplicateMethods, 0, "copied.go", 2, Partial)
	})
}

func assertDuplicateDelta(t *testing.T, before, after map[string]string, active RuleID, threshold int, wantPath string, wantLine int, status Status) {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeSources := func(sources map[string]string) {
		t.Helper()
		for name, source := range sources {
			path := filepath.Join(repo, name)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			writeFixtureSource(t, path, source)
		}
	}
	writeSources(before)
	base := commitFixture(t, repo, "base")
	writeSources(after)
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
		setting := policy.Rule(Go, id)
		setting.Enabled = id == active
		if id == DuplicateStringLiterals && threshold == 0 {
			setting.Threshold = 2
		}
		if setting.Enabled && threshold != 0 {
			setting.Threshold = threshold
		}
		policy.Rules[Go][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != status {
		t.Fatalf("wanted %s, got %s (%v): %+v", status, result.Status, err, result.Coverage)
	}
	if wantPath == "" {
		if len(result.Findings) != 0 {
			t.Fatalf("existing occurrences produced new findings: %+v", result.Findings)
		}
		return
	}
	if len(result.Findings) != 1 {
		t.Fatalf("expected one new occurrence at %s:%d, got %+v", wantPath, wantLine, result.Findings)
	}
	finding := result.Findings[0]
	if finding.Path != wantPath || finding.Range.StartLine != wantLine || finding.RuleID != active || len(finding.Related) != 1 {
		t.Fatalf("unexpected duplicate evidence: %+v", finding)
	}
}

func TestDuplicateStringGroupsAfterMove(t *testing.T) {
	const header = "package sample\n"
	const anchor = "var anchor = \"arrival marker\"\n"
	const literal = "func moved() string { return \"arrival marker\" }\n"
	const additions = "var first = \"arrival marker\"\nvar second = \"arrival marker\"\n"
	policy := DefaultPolicy()
	for id, settings := range policy.Rules[Go] {
		settings.Enabled = id == DuplicateStringLiterals
		policy.Rules[Go][id] = settings
	}
	result := pinnedStructuralResult(t,
		map[string]string{"old.go": header + anchor + literal, "new.go": header + "var keep = true\n"},
		map[string]string{"old.go": header + anchor, "new.go": header + "var keep = true\n" + literal + additions}, policy)
	groups := result.StringDuplicateGroups()
	if result.Status != Complete || len(result.Findings) != 2 || len(groups) != 1 || groups[0].Occurrences != 4 || len(groups[0].Locations) != 3 {
		t.Fatalf("status %s, findings %+v, groups %+v", result.Status, result.Findings, groups)
	}
	if result.Findings[0].Range.StartLine != 4 || result.Findings[1].Range.StartLine != 5 {
		t.Errorf("unexpected finding positions: %+v", result.Findings)
	}
	if legacy := result.LegacyStringDuplicateGroups(); len(legacy) != 0 {
		t.Fatalf("a new report should display measurements as diagnostics: %+v", legacy)
	}
	for _, finding := range result.Findings {
		if finding.Publication == nil || finding.Publication.InlineEligible {
			t.Fatalf("expected a suppressed measurement: %+v", finding)
		}
	}
}
