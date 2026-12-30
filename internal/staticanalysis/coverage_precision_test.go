package staticanalysis

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const fixturePackage = "package precision\n"

func TestTextLimitAppliesOnlyToAmbiguousRules(t *testing.T) {
	const name = "lines.go"
	const tail = "func stable() {}\n"
	for _, test := range []struct {
		name, old, added string
		ambiguous        RuleID
	}{
		{"long replacement", "// base " + strings.Repeat("x", 126), "// " + strings.Repeat("x", 120), MaxLineLength},
		{"spaces", "// old  ", "// added ", TrailingWhitespace},
	} {
		t.Run(test.name, func(t *testing.T) {
			old := fixturePackage + test.old + "\n" + tail
			head := fixturePackage + test.added + "\n// extra\n" + tail
			report := pinnedStructuralResult(t, map[string]string{name: old}, map[string]string{name: head}, DefaultPolicy())
			if report.Status != Partial {
				t.Fatalf("unresolved replacement has status %s", report.Status)
			}
			for _, check := range report.Coverage[0].Rules {
				if (check.RuleID == test.ambiguous) != (check.Reason == "limited_text_comparison") {
					t.Errorf("unexpected coverage for %s: %+v", test.ambiguous, check)
				}
			}
		})
	}
}

const commonBlockPrefix = "x += 1\nx += 2\nx += 3\n"

func TestDuplicateBlocksAcrossCommonPrefixes(t *testing.T) {
	const block = commonBlockPrefix + "x *= 73\nx *= 74\nx *= 75\nx *= 76\nx *= 77\nx *= 78\nx *= 79\n"
	report := compareSharedPrefixBlocks(t, 10, 10, commonBlockPrefix, block)
	if report.Status != Complete || len(report.Findings) != 1 || len(report.Findings[0].Related) != 1 {
		t.Fatalf("missed duplicate after shared prefixes: %s %+v", report.Status, report.Findings)
	}
}

const denseDuplicateBlock = "x |= 67\nx |= 68\nx |= 69\nx |= 70\nx |= 71\nx |= 72\nx |= 73\nx |= 74\nx |= 75\nx |= 76\n"

func TestDuplicateBlocksAfterDenseCommonPrefixes(t *testing.T) {
	report := compareSharedPrefixBlocks(t, 650, 650, commonBlockPrefix, denseDuplicateBlock)
	checkDuplicateBlockLength(t, report, 10)
}

func TestDuplicateBlocksKeepRareMatchesWithPopularPrefixes(t *testing.T) {
	const copies = 650
	for _, test := range []struct {
		name        string
		lines, base int
		wantPopular bool
		status      Status
	}{
		{"six common lines", 6, copies, false, Complete},
		{"nine common lines", 9, copies, false, Complete},
		{"existing qualifying prefix", 10, copies, false, Partial},
		{"new qualifying prefix", 10, 1, true, Partial},
	} {
		t.Run(test.name, func(t *testing.T) {
			var prefix strings.Builder
			for i := range test.lines {
				fmt.Fprintf(&prefix, "x += %d\n", i+2)
			}
			report := compareSharedPrefixBlocks(t, test.base, copies, prefix.String(), denseDuplicateBlock)
			if report.Status != test.status || (len(report.Findings) > 1) != test.wantPopular {
				t.Fatalf("unexpected coverage or duplicate count: %s, %d", report.Status, len(report.Findings))
			}
			prefixEnd := 1 + copies*(test.lines+13)
			if !slices.ContainsFunc(report.Findings, func(f Finding) bool {
				return f.Head != nil && *f.Head == 10 && len(f.Related) == 1 && f.Range.StartLine > prefixEnd
			}) {
				t.Fatal("rare ten-line copy was lost")
			}
		})
	}
}

func TestDuplicateBlocksFindRareSuffixWithinStatement(t *testing.T) {
	const prefix = "x += 2\nx += 3\nx += 4\nx += 5\nx += 6\nx += 7\nx += 8\nx += 9\nx += 10\n"
	const last = "x ^= 11+12+13+14+15+16+17+18+19+20+21+22+23+24+25+26+"
	var source strings.Builder
	source.WriteString(fixturePackage)
	for i := range 650 {
		fmt.Fprintf(&source, "func f%d(x int){\n%s%s%d\n}\n", i, prefix, last, 1000+i)
	}
	fmt.Fprintf(&source, "func a(x int){\n%s%s9999\n}\nfunc b(x int){\n%s%s9999\n}\n", prefix, last, prefix, last)
	report := compareDuplicateBlocks(t, fixturePackage, source.String())
	checkDuplicateBlockLength(t, report, 10)
	finding := report.Findings[0]
	if finding.Range.StartLine != 7815 || finding.Range.EndLine != 7824 {
		t.Fatalf("duplicate does not cover the complete statements: %+v", finding.Range)
	}
}

func TestDuplicateBlocksKeepWiderStatementMatch(t *testing.T) {
	report := compareSharedPrefixBlocks(t, 0, 0, "", "x += 9\n"+denseDuplicateBlock)
	checkDuplicateBlockLength(t, report, 11)
}

func checkDuplicateBlockLength(t *testing.T, report Result, lines int) {
	t.Helper()
	if len(report.Findings) != 1 || len(report.Findings[0].Related) != 1 ||
		report.Findings[0].Head == nil || *report.Findings[0].Head != lines {
		t.Fatalf("expected one %d-line duplicate: %s %+v", lines, report.Status, report.Findings)
	}
}

func compareSharedPrefixBlocks(t *testing.T, baseCount, count int, prefix, block string) Result {
	t.Helper()
	var source strings.Builder
	source.WriteString(fixturePackage)
	baseEnd := source.Len()
	for i := 0; i < count; i++ {
		fmt.Fprintf(&source, "func f%d(x int) int {\n%s", i, prefix)
		for j := 0; j < 10; j++ {
			fmt.Fprintf(&source, "x ^= %d\n", 100+i*100+j)
		}
		source.WriteString("return x\n}\n")
		if i < baseCount {
			baseEnd = source.Len()
		}
	}
	base := source.String()[:baseEnd]
	fmt.Fprintf(&source, "func a(x int) int {\n%sreturn x+1\n}\nfunc b(x int) int {\n%sreturn x+2\n}\n", block, block)
	return compareDuplicateBlocks(t, base, source.String())
}

func TestDuplicateBlocksSkipShortRegions(t *testing.T) {
	var source strings.Builder
	source.WriteString(fixturePackage)
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&source, "func f%d() { println(1, 2, 3, 4, 5) }\n", i)
	}
	report := compareDuplicateBlocks(t, fixturePackage, source.String())
	if report.Status != Complete || len(report.Findings) != 0 {
		t.Fatalf("short regions consumed comparison budget: %s %+v", report.Status, report.Findings)
	}
}

func compareDuplicateBlocks(t *testing.T, before, after string) Result {
	t.Helper()
	policy := DefaultPolicy()
	for _, id := range RuleIDs() {
		rule := policy.Rule(Go, id)
		rule.Enabled = id == DuplicateCodeBlocks
		policy.Rules[Go][id] = rule
	}
	const file = "prefixes.go"
	return pinnedStructuralResult(t, map[string]string{file: before}, map[string]string{file: after}, policy)
}

func TestDuplicateBaseBudgetDropsUnverifiedGroup(t *testing.T) {
	source := review.SourceSnapshot{Path: "budget.go", Content: fixturePackage + "var a = 1\n"}
	metrics, err := parseGoMetrics(t.Context(), &source)
	if err != nil || !metrics.complete {
		t.Fatalf("parse budget fixture: %v", err)
	}
	file := newDuplicateFile(t.Context(), analyzedSource{path: source.Path, language: Go, metrics: metrics})
	group := &duplicateGroup{after: []duplicateOccurrence{{file: file, start: 0, end: 2}, {file: file, start: 2, end: 4}}}
	index := duplicateBlockIndex{
		minimum: 1, seedSize: 1, powers: duplicatePowers(),
		groups:  []*duplicateGroup{group},
		regions: map[*duplicateFile][]duplicateBlockRegion{file: {{0, 2}}},
		budget:  &duplicateBudget{ctx: t.Context(), left: 3},
	}
	key := file.key(0, 1, index.powers)
	index.indexBase(duplicateSeeds{key: {{file: file, start: 0}}})
	if index.budget.left >= 0 || len(index.groups) != 0 {
		t.Fatalf("partially compared Base produced %d groups, remaining budget %d", len(index.groups), index.budget.left)
	}
}
