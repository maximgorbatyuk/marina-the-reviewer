package staticanalysis

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const (
	duplicateCopyPath     = "copy.go"
	duplicateOriginalPath = "original.go"
	fixtureBaseLabel      = "base"
	fixtureHeadLabel      = "head"
)

func newFixtureRepository(t *testing.T) string {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	return repo
}

func TestStaticDuplicates(t *testing.T) {
	repo := newFixtureRepository(t)
	const repeated = `	n += 1
	n += 2
	n += 3
	n += 4
	n += 5
	n += 6
	n += 7
	n += 8
	n += 9
	n += 10
`
	const baseCode = `package sample
var caption = "mile marker"
func original() int { return 31 }
func blockOriginal(n int) int {
` + repeated + `	return n
}
`
	writeFixtureSource(t, filepath.Join(repo, duplicateOriginalPath), baseCode)
	base := commitFixture(t, repo, fixtureBaseLabel)
	const headCode = `package sample
var description = "mile\u0020marker"
func copied() int { return 31 }
func blockCopy(n int) int {
` + repeated + `	return n*2
}
`
	writeFixtureSource(t, filepath.Join(repo, duplicateCopyPath), headCode)
	head := commitFixture(t, repo, fixtureHeadLabel)
	result := duplicateFixtureResult(t, repo, base, head, Go, duplicateRuleIDs()...)
	want := map[RuleID]int{"DUPLICATE_STRING_LITERALS": 2, "DUPLICATE_METHODS": 3, "DUPLICATE_CODE_BLOCKS": 5}
	if len(result.Findings) != len(want) || result.CheckedFiles != 1 {
		t.Fatalf("expected three new occurrences and one checked path, got %s %+v", result.Status, result.Findings)
	}
	assertDuplicateLines(t, result, want)
}

func assertDuplicateLines(t *testing.T, result Result, want map[RuleID]int) {
	t.Helper()
	for _, finding := range result.Findings {
		line, ok := want[finding.RuleID]
		if !ok || finding.Path != duplicateCopyPath || finding.Range.StartLine != line {
			t.Errorf("unexpected duplicate in Head: %+v", finding)
		}
		if len(finding.Related) != 1 || finding.Related[0].Path != duplicateOriginalPath {
			t.Errorf("unexpected duplicate evidence: %+v", finding)
		}
		if strings.Contains(finding.Message, "mile marker") {
			t.Fatal("report included the string literal")
		}
		if finding.RuleID != DuplicateMethods && !atDuplicateThreshold(finding) {
			t.Errorf("equal lower bound did not produce evidence: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
}

func atDuplicateThreshold(f Finding) bool {
	return f.Threshold != nil && f.Threshold.Kind == LowerBound && f.Head != nil && *f.Head == f.Threshold.Value
}

func duplicateMethodSelection(t *testing.T) Selection {
	t.Helper()
	const body = " {\n" + "  n += 5\n  n += 6\n  n += 7\n  n += 8\n  n += 9\n  n += 10\n  n += 11\n  n += 12\n  n += 13\n  n += 14\n  return n\n}\n"
	repo := newFixtureRepository(t)
	path := filepath.Join(repo, "methods.go")
	baseContent := "package demo\nfunc first(n int) int" + body
	writeFixtureSource(t, path, baseContent)
	base := commitFixture(t, repo, fixtureBaseLabel)
	writeFixtureSource(t, path, baseContent+"func second(n int) int"+body+"func third(n int) int"+body)
	head := commitFixture(t, repo, fixtureHeadLabel)
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	return selection
}

func TestStaticDuplicatesPreferMethod(t *testing.T) {
	selection := duplicateMethodSelection(t)
	policy := DefaultPolicy()
	for _, id := range RuleIDs() {
		rule := policy.Rule(Go, id)
		rule.Enabled = id == DuplicateMethods || id == DuplicateCodeBlocks
		policy.Rules[Go][id] = rule
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || len(report.Findings) != 2 {
		t.Fatalf("expected one finding per new copy: %v %+v", err, report.Findings)
	}
	for i, finding := range report.Findings {
		if finding.RuleID != DuplicateMethods || finding.Symbol != []string{"second", "third"}[i] ||
			len(finding.Related) != 1 || finding.Related[0].Range.StartLine != 2 {
			t.Errorf("unexpected copy: %+v", finding)
		}
	}
	assertBlocksWithoutMethods(t, selection, policy)
}

func assertBlocksWithoutMethods(t *testing.T, selection Selection, policy Policy) {
	t.Helper()
	rule := policy.Rule(Go, DuplicateMethods)
	rule.Enabled = false
	policy.Rules[Go][DuplicateMethods] = rule
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || len(report.Findings) != 2 {
		t.Fatalf("expected repeated blocks without the method rule: %v %+v", err, report.Findings)
	}
	for _, finding := range report.Findings {
		if finding.RuleID != DuplicateCodeBlocks || finding.Head == nil || *finding.Head != 11 {
			t.Errorf("unexpected block: %+v", finding)
		}
	}
}

func BenchmarkStaticDuplicates(b *testing.B) {
	for _, repeats := range []int{128, 512, 2048} {
		b.Run(fmt.Sprint(repeats), func(b *testing.B) {
			body := "func adjust(n int) int {\n" + strings.Repeat("  n += 5\n", repeats) + "  return n\n}\n"
			var sources []*duplicateFile
			for i, name := range []string{"initial.go", "copied.go"} {
				content := "package demo\n" + strings.Replace(body, "adjust", fmt.Sprintf("adjust%d", i), 1)
				sources = append(sources, duplicateBenchmarkFile(b, name, content))
			}
			powers := duplicatePowers()
			files := [2][]*duplicateFile{review.Head: sources}
			b.ReportAllocs()
			for b.Loop() {
				budget := duplicateBudget{ctx: b.Context(), left: maxDuplicateComparisons}
				duplicateBlocks(files, powers, nil, 10, &budget)
			}
		})
	}
}

func duplicateBenchmarkFile(b *testing.B, path, content string) *duplicateFile {
	b.Helper()
	metrics, err := parseGoMetrics(b.Context(), &review.SourceSnapshot{Path: path, Content: content})
	if err != nil || !metrics.complete {
		b.Fatalf("benchmark fixture failed to parse: %v", err)
	}
	source := analyzedSource{path: path, report: true, language: Go, metrics: metrics}
	file := newDuplicateFile(b.Context(), source)
	if file == nil {
		b.Fatal("benchmark fixture failed to normalize")
	}
	return file
}

func TestStaticDuplicateBudget(t *testing.T) {
	metrics, err := parseGoMetrics(t.Context(), &review.SourceSnapshot{Path: "repeat.go",
		Content: "package sample\nfunc repeat(n int) {\n" + strings.Repeat("n++\n", 24) + "}\n"})
	if err != nil || !metrics.complete {
		t.Fatalf("parse fixture: %v", err)
	}
	file := newDuplicateFile(t.Context(), analyzedSource{path: "repeat.go", language: Go, metrics: metrics})
	budget := duplicateBudget{ctx: t.Context(), left: 2}
	files := [2][]*duplicateFile{review.Head: {file}}
	if _, limited := duplicateBlocks(files, duplicatePowers(), nil, 3, &budget); !limited {
		t.Fatal("an exhausted budget should limit block coverage")
	}
}

func TestStaticDuplicateBlocksPhysicalLines(t *testing.T) {
	for _, test := range []struct {
		name, value string
		findings    int
	}{
		{"blank", "`first\n" + strings.Repeat("\n", 10) + "last`", 0},
		{"nonblank", "`first\n" + strings.Repeat("middle\n", 10) + "last`", 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := newFixtureRepository(t)
			writeFixtureSource(t, filepath.Join(repo, duplicateOriginalPath),
				"package sample\nfunc original() string { return "+test.value+" }\n")
			base := commitFixture(t, repo, fixtureBaseLabel)
			writeFixtureSource(t, filepath.Join(repo, duplicateCopyPath),
				"package sample\nfunc copied() string { return "+test.value+" }\n")
			head := commitFixture(t, repo, fixtureHeadLabel)
			result := duplicateFixtureResult(t, repo, base, head, Go, DuplicateCodeBlocks)
			if len(result.Findings) != test.findings {
				t.Fatalf("got %d block matches, want %d: %+v", len(result.Findings), test.findings, result.Coverage)
			}
			for _, finding := range result.Findings {
				if finding.Head == nil || *finding.Head != 12 || finding.Range.StartLine != 2 || finding.Range.EndLine != 13 {
					t.Fatalf("invalid source position or line count: %+v", finding)
				}
			}
		})
	}
}

func TestStaticDuplicateBlocksOverlap(t *testing.T) {
	repo := newFixtureRepository(t)
	path := filepath.Join(repo, "sample.go")
	writeFixtureSource(t, path, "package sample\nvar initial = 0\n")
	base := commitFixture(t, repo, fixtureBaseLabel)
	writeFixtureSource(t, path, "package sample\nfunc example(n int) int {\n"+strings.Repeat("n++\n", 25)+"return n\n}\n")
	head := commitFixture(t, repo, fixtureHeadLabel)
	result := duplicateFixtureResult(t, repo, base, head, Go, DuplicateCodeBlocks)
	if len(result.Findings) != 1 || len(result.Findings[0].Related) != 1 || result.Status != Partial {
		t.Fatalf("expected one disjoint copy and a visible seed limit: %s %+v", result.Status, result.Findings)
	}
	finding := result.Findings[0]
	if finding.Range.StartLine <= finding.Related[0].Range.EndLine {
		t.Fatalf("overlapping intervals: %+v", finding)
	}
}

func TestStaticDuplicateOuterMethodPriority(t *testing.T) {
	repo := newFixtureRepository(t)
	var body strings.Builder
	body.WriteString("function nested(n) { return n + 42; }\n")
	for i := 1; i <= 11; i++ {
		fmt.Fprintf(&body, "x += %d;\n", i)
	}
	body.WriteString("return nested(x);\n}\n")
	writeFixtureSource(t, filepath.Join(repo, "one.mjs"), "export function one(x) {\n"+body.String())
	base := commitFixture(t, repo, fixtureBaseLabel)
	writeFixtureSource(t, filepath.Join(repo, "two.mjs"), "export function two(x) {\n"+body.String())
	head := commitFixture(t, repo, fixtureHeadLabel)
	result := duplicateFixtureResult(t, repo, base, head, JavaScript, DuplicateCodeBlocks, DuplicateMethods)
	method := false
	for _, finding := range result.Findings {
		if finding.RuleID == DuplicateCodeBlocks {
			t.Fatalf("contained block duplicated method evidence: %+v", finding)
		}
		method = method || (finding.RuleID == DuplicateMethods && finding.Symbol == "two")
	}
	if !method {
		t.Fatalf("outer method was missed: %+v", result.Findings)
	}
}

func duplicateFixtureResult(t *testing.T, repo, base, head string, language Language, ids ...RuleID) Result {
	t.Helper()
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
		rule := policy.Rule(language, id)
		rule.Enabled = slices.Contains(ids, id)
		if id == DuplicateStringLiterals {
			rule.Threshold = 2
		}
		policy.Rules[language][id] = rule
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

func TestStaticDuplicateBlockWithClosure(t *testing.T) {
	body := "n += 11\nn -= 12\nn *= 13\n" +
		"apply := func(x int) int {\n x += 14\n x *= 15\n return x\n}\n" +
		"n += apply(n)\nn -= 16\nn *= 17\n"
	repo := newFixtureRepository(t)
	writeFixtureSource(t, filepath.Join(repo, duplicateOriginalPath),
		"package sample\nfunc original(n int) int {\n"+body+"return n\n}\n")
	base := commitFixture(t, repo, fixtureBaseLabel)
	writeFixtureSource(t, filepath.Join(repo, duplicateCopyPath),
		"package sample\nfunc copy(n int) int {\n"+body+"return -n\n}\n")
	head := commitFixture(t, repo, fixtureHeadLabel)
	result := duplicateFixtureResult(t, repo, base, head, Go, DuplicateCodeBlocks, DuplicateMethods)
	if len(result.Findings) != 1 || result.Findings[0].RuleID != DuplicateCodeBlocks ||
		result.Findings[0].Head == nil || *result.Findings[0].Head != 11 {
		t.Fatalf("a repeated block should include its nested declaration: %+v", result.Findings)
	}
}

func repeatedStatements(language Language) string {
	var repeated strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&repeated, "n += %d", i)
		if language != Go {
			repeated.WriteByte(';')
		}
		repeated.WriteByte('\n')
	}
	return repeated.String()
}

func TestStaticDuplicateLanguageMatrix(t *testing.T) {
	cases := []struct {
		language                                       Language
		extension, prefix, method, block, tail, suffix string
	}{
		{Go, ".go", "package sample\n", "func markerNAME() string { return \"Сигнал\" }\n",
			"func blockNAME(n int) int {\n", "return nFACTOR\n}\n", ""},
		{Java, ".java", "class TypeNAME {\n", "String marker() { return \"Сигнал\"; }\n",
			"int block(int n) {\n", "return nFACTOR;\n}\n", "}\n"},
		{CSharp, ".cs", "class TypeNAME {\n", "string Marker() { return \"Сигнал\"; }\n",
			"int Block(int n) {\n", "return nFACTOR;\n}\n", "}\n"},
		{Rust, ".rs", "", "fn markerNAME() -> &'static str { \"Сигнал\" }\n",
			"fn blockNAME(mut n: i32) -> i32 {\n", "nFACTOR\n}\n", ""},
		{JavaScript, ".mjs", "", "export function markerNAME() { return \"Сигнал\"; }\n",
			"export function blockNAME(n) {\n", "return nFACTOR;\n}\n", ""},
		{TypeScript, ".mts", "", "export function markerNAME(): string { return \"Сигнал\"; }\n",
			"export function blockNAME(n: number): number {\n", "return nFACTOR;\n}\n", ""},
	}
	for _, test := range cases {
		t.Run(string(test.language), func(t *testing.T) {
			repo := newFixtureRepository(t)
			code := test.prefix + test.method + test.block + repeatedStatements(test.language) + test.tail + test.suffix
			originalPath, copyPath := "Original"+test.extension, "Copy"+test.extension
			writeFixtureSource(t, filepath.Join(repo, originalPath), strings.NewReplacer("NAME", "Original", "FACTOR", "").Replace(code))
			base := commitFixture(t, repo, fixtureBaseLabel)
			writeFixtureSource(t, filepath.Join(repo, copyPath), strings.NewReplacer("NAME", "Copy", "FACTOR", "*2").Replace(code))
			head := commitFixture(t, repo, fixtureHeadLabel)
			result := duplicateFixtureResult(t, repo, base, head, test.language, duplicateRuleIDs()...)
			if result.Status != Complete || len(result.Findings) != 3 {
				t.Fatalf("expected one new occurrence per duplicate rule: %s %+v", result.Status, result.Findings)
			}
			var ids []RuleID
			for _, finding := range result.Findings {
				if finding.Path != copyPath || len(finding.Related) != 1 || finding.Related[0].Path != originalPath {
					t.Fatalf("unexpected pinned evidence: %+v", finding)
				}
				ids = append(ids, finding.RuleID)
			}
			slices.Sort(ids)
			if !slices.Equal(ids, duplicateRuleIDs()) {
				t.Fatalf("unexpected rules: %v", ids)
			}
		})
	}
}

func TestDuplicateStringCalibration(t *testing.T) {
	const source = `const aa = 'abc'
const ab = 'abc'
const ac = 'abc'
const ba = 'éλ猫😺'
const bb = 'éλ猫\u{1f63a}'
const bc = 'éλ猫😺'
const da = 'ab😺'
const db = 'ab\uD83D\uDE3A'
const dc = 'ab\u{1f63a}'
const ca = 'another value'
const cb = 'another value'
`
	check := func(t *testing.T, policy Policy, want int, severity Severity) {
		result := pinnedStructuralResult(t, nil, map[string]string{"fixture.js": source}, policy)
		var found []Finding
		for _, finding := range result.Findings {
			if finding.RuleID == DuplicateStringLiterals {
				found = append(found, finding)
			}
		}
		if len(found) != want {
			t.Fatalf("want %d findings, got %+v", want, found)
		}
		for _, finding := range found {
			if finding.Severity != severity || finding.Head == nil || *finding.Head < 2 {
				t.Errorf("unexpected finding %+v", finding)
			}
		}
	}
	t.Run("defaults", func(t *testing.T) { check(t, DefaultPolicy(), 2, Info) })
	t.Run("previous settings", func(t *testing.T) {
		policy, err := parsePolicy([]byte("duplicate_string_literals = 2\nmin_duplicate_string_length = 0\nseverity.duplicate_string_literals = 'warning'\n"))
		if err != nil {
			t.Fatal(err)
		}
		check(t, policy, 7, Warning)
	})
}
