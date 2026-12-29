package staticanalysis

import (
	"context"
	"errors"
	"testing"
)

func TestStaticSymbolDelta(t *testing.T) {
	named := func(name, owner, signature, body string, lines, complexity int) goFunctionMetrics {
		return goFunctionMetrics{
			owner: owner, name: name, signature: signature, fingerprint: body,
			values: map[RuleID]int{MaxFunctionLines: lines, MaxCyclomaticComplexity: complexity},
		}
	}
	file := func(path, predecessor, pkg string, report bool, functions ...goFunctionMetrics) goAnalyzedFile {
		return goAnalyzedFile{
			path: path, predecessor: predecessor, report: report,
			metrics: goSourceMetrics{packageName: pkg, complete: true, functions: functions},
		}
	}
	assert := func(t *testing.T, base, head []goAnalyzedFile, want ...goFunctionMatch) {
		t.Helper()
		got, err := matchGoFunctions(t.Context(), base, head)
		if err != nil || len(got) != len(want) {
			t.Fatalf("got %d matches, want %d, error = %v", len(got), len(want), err)
		}
		for i, match := range got {
			expected := want[i]
			if match.file != expected.file || match.function.name != expected.function.name || match.function.owner != expected.function.owner || match.ambiguous != expected.ambiguous {
				t.Fatalf("match %d = %+v, want %+v", i, match, expected)
			}
			if expected.before == nil {
				if match.before != nil {
					t.Fatalf("match %d compared to %+v without evidence", i, match.before)
				}
				continue
			}
			if match.before == nil || match.before.fingerprint != expected.before.fingerprint ||
				match.before.values[MaxFunctionLines] != expected.before.values[MaxFunctionLines] ||
				match.before.values[MaxCyclomaticComplexity] != expected.before.values[MaxCyclomaticComplexity] {
				t.Fatalf("match %d compared to %+v, want %+v", i, match.before, expected.before)
			}
		}
	}

	t.Run("pin file and receiver through signature change", func(t *testing.T) {
		prior := named("Apply", "Store", "(string) bool", "old", 85, 10)
		after := named("Apply", "Store", "(string, int) bool", "changed", 72, 17)
		other := named("Apply", "Cache", prior.signature, prior.fingerprint, 135, 20)
		assert(t,
			[]goAnalyzedFile{file("data/store.go", "", "data", false, prior, other)},
			[]goAnalyzedFile{file("data/renamed.go", "data/store.go", "data", true, after)},
			goFunctionMatch{file: "data/renamed.go", function: after, before: &prior})
	})

	t.Run("renamed function and closure move across files", func(t *testing.T) {
		prior := named("Old", "", "()", "outer", 85, 16)
		priorClosure := named("func literal", "", "()", "inner", 70, 18)
		priorClosure.closure, priorClosure.parent = true, "Old"
		after, afterClosure := prior, priorClosure
		after.name, afterClosure.parent = "Renamed", "Renamed"
		assert(t,
			[]goAnalyzedFile{file("old.go", "", "main", false, prior, priorClosure)},
			[]goAnalyzedFile{file("new.go", "", "main", true, after, afterClosure)},
			goFunctionMatch{file: "new.go", function: after, before: &prior},
			goFunctionMatch{file: "new.go", function: afterClosure, before: &priorClosure})
	})

	t.Run("retained context consumes original before assessing copy", func(t *testing.T) {
		original := named("Original", "", "()", "unchanged", 85, 18)
		copied := original
		copied.name = "Copy"
		assert(t,
			[]goAnalyzedFile{file("base.go", "", "main", false, original)},
			[]goAnalyzedFile{
				file("copy.go", "", "main", true, copied),
				file("base.go", "base.go", "main", false, original),
			},
			goFunctionMatch{file: "copy.go", function: copied})
	})

	t.Run("a rename in the pinned file wins over the same body elsewhere", func(t *testing.T) {
		prior := named("Old", "", "()", "outer", 85, 16)
		other := named("Other", "", "()", "outer", 90, 16)
		after := prior
		after.name = "Renamed"
		assert(t,
			[]goAnalyzedFile{file("old.go", "", "main", false, prior), file("other.go", "", "main", false, other)},
			[]goAnalyzedFile{file("old.go", "old.go", "main", true, after)},
			goFunctionMatch{file: "old.go", function: after, before: &prior})
	})

	t.Run("duplicate move candidates limited both directions", func(t *testing.T) {
		first := named("First", "", "()", "same", 85, 17)
		second := named("Second", "", "()", "same", 88, 17)
		for _, test := range []struct{ before, after []goFunctionMetrics }{
			{[]goFunctionMetrics{first, second}, []goFunctionMetrics{named("Single", "", "()", "same", 91, 17)}},
			{[]goFunctionMetrics{named("Single", "", "()", "same", 91, 17)}, []goFunctionMetrics{first, second}},
		} {
			want := make([]goFunctionMatch, 0, len(test.after))
			for _, fn := range test.after {
				want = append(want, goFunctionMatch{file: "after.go", function: fn, ambiguous: true})
			}
			assert(t,
				[]goAnalyzedFile{file("before.go", "", "main", false, test.before...)},
				[]goAnalyzedFile{file("after.go", "", "main", true, test.after...)}, want...)
		}
	})

	t.Run("repeated local declarations follow exact bodies", func(t *testing.T) {
		first := named("init", "", "()", "first", 85, 17)
		second := named("init", "", "()", "second", 88, 20)
		assert(t,
			[]goAnalyzedFile{file("init.go", "", "main", false, first, second)},
			[]goAnalyzedFile{file("init.go", "init.go", "main", true, second, first)},
			goFunctionMatch{file: "init.go", function: second, before: &second},
			goFunctionMatch{file: "init.go", function: first, before: &first})
	})

	t.Run("identities do not cross receivers and Go directories", func(t *testing.T) {
		prior := named("Run", "Worker", "()", "old", 90, 16)
		otherReceiver := named("Run", "Coordinator", prior.signature, prior.fingerprint, 90, 16)
		otherScope := named("Run", prior.owner, prior.signature, "new", 95, 18)
		assert(t,
			[]goAnalyzedFile{file("a/base.go", "", "samepkg", false, prior)},
			[]goAnalyzedFile{
				file("a/new.go", "", "samepkg", true, otherReceiver),
				file("b/new.go", "", "samepkg", true, otherScope),
			},
			goFunctionMatch{file: "a/new.go", function: otherReceiver},
			goFunctionMatch{file: "b/new.go", function: otherScope})
	})

	t.Run("pinned counterparts do not borrow from another build variant", func(t *testing.T) {
		linux := named("Run", "", "()", "linux", 80, 17)
		darwin := named("Run", "", "()", "darwin", 95, 19)
		after := linux
		after.fingerprint = darwin.fingerprint
		assert(t,
			[]goAnalyzedFile{
				file("run_linux.go", "", "main", false, linux),
				file("run_darwin.go", "", "main", false, darwin),
			},
			[]goAnalyzedFile{file("run_linux.go", "run_linux.go", "main", true, after)},
			goFunctionMatch{file: "run_linux.go", function: after, before: &linux})
	})

	t.Run("unpinned build variants remain ambiguous on package identity alone", func(t *testing.T) {
		linux := named("Run", "", "()", "old-linux", 80, 17)
		darwin := named("Run", "", "()", "old-darwin", 95, 19)
		newLinux := named("Run", "", "()", "new-linux", 85, 17)
		newDarwin := named("Run", "", "()", "new-darwin", 100, 19)
		assert(t,
			[]goAnalyzedFile{
				file("run_linux.go", "", "main", false, linux),
				file("run_darwin.go", "", "main", false, darwin),
			},
			[]goAnalyzedFile{
				file("new_linux.go", "", "main", true, newLinux),
				file("new_darwin.go", "", "main", true, newDarwin),
			},
			goFunctionMatch{file: "new_linux.go", function: newLinux, ambiguous: true},
			goFunctionMatch{file: "new_darwin.go", function: newDarwin, ambiguous: true})
	})

	t.Run("unavailable or ambiguous Base differs from a new function", func(t *testing.T) {
		prior := named("Run", "", "()", "old", 85, 16)
		changed := named("Run", "", "()", "changed", 90, 18)
		missing := file("unavailable.go", "unavailable.go", "main", true, prior)
		missing.baseUnavailable = true
		assert(t,
			[]goAnalyzedFile{file("base.go", "", "main", false, prior)},
			[]goAnalyzedFile{
				missing,
				file("absent.go", "absent.go", "main", true, prior),
				file("moved.go", "", "main", true, changed),
			},
			goFunctionMatch{file: "unavailable.go", function: prior, ambiguous: true},
			goFunctionMatch{file: "absent.go", function: prior, ambiguous: true},
			goFunctionMatch{file: "moved.go", function: changed, ambiguous: true})
	})

	t.Run("an unreadable Head cannot prove the original disappeared", func(t *testing.T) {
		prior := named("Original", "", "()", "existing", 85, 18)
		missing := goAnalyzedFile{path: "original.go", predecessor: "original.go"}
		after := prior
		after.name = "CopyOrMove"
		assert(t,
			[]goAnalyzedFile{file("original.go", "", "main", false, prior)},
			[]goAnalyzedFile{missing, file("new.go", "", "main", true, after)},
			goFunctionMatch{file: "new.go", function: after, ambiguous: true})
	})

	t.Run("canceled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if got, err := matchGoFunctions(ctx, nil, nil); got != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("got %+v and %v, want cancellation", got, err)
		}
	})
}
