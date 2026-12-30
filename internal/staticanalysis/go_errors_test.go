package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticGoIgnoredErrorEvidence(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	filename := filepath.Join(repo, "uses.go")
	const baseSource = `package fixture

import "fixture.invalid/provider"

type Failure = error
type Custom interface { Error() string }
type Job struct{}

func pair() (int, Failure) { return 0, nil }
func single() Failure { return nil }
func specific() Custom { return nil }
func (Job) Run() error { return nil }

func existing() { _ = single() }
`
	writeFixtureSource(t, filename, baseSource)
	base := commitFixture(t, repo, "base")
	const added = `

func review() error {
	_ = single()                // Want finding.
	value, _ := pair()          // Want finding.
	var _, _ = pair()           // Want finding.
	pair()                      // Want finding.
	Job{}.Run()                 // Want finding.
	defer single()              // Want finding.
	go single()                 // Want finding.
	_ = specific()
	_ = error(nil)
	_, err := pair()
	_ = err
	_ = value
	if err := single(); err != nil {
		return err
	}
	return single()
}

func shadow(single func() int) {
	_ = single()
	func() {
		_ = single()
	}()
}

func nested() {
	func() {
		_ = single()             // Want finding.
	}()
}

func unknown() error {
	_ = provider.Read()
	return provider.Read()
}
`
	headSource := strings.Replace(baseSource, "func existing()", "// Existing call moved down one line.\nfunc existing()", 1) + added
	writeFixtureSource(t, filename, headSource)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	const ignored RuleID = "IGNORED_ERROR"
	policy := DefaultPolicy()
	for _, id := range RuleIDs() {
		setting := policy.Rule(Go, id)
		setting.Enabled = id == ignored
		policy.Rules[Go][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != Complete || len(result.Findings) != 8 {
		t.Fatalf("expected eight proved discarded errors and complete coverage, got %s %+v", result.Status, result.Findings)
	}
	lines := strings.Split(headSource, "\n")
	for _, finding := range result.Findings {
		if finding.RuleID != ignored || finding.Range.StartLine < 1 || finding.Range.StartLine > len(lines) ||
			!strings.Contains(lines[finding.Range.StartLine-1], "Want finding.") {
			t.Errorf("unexpected discarded error: %+v", finding)
		}
	}
	for _, rule := range result.Coverage[0].Rules {
		if rule.RuleID == ignored && (rule.Status != "violation" || rule.Reason != externalGoErrorType || !rule.EvidenceLimited) {
			t.Errorf("unknown call coverage was not kept: %+v", rule)
		}
	}
}

func TestStaticGoPinnedDiscardDeltas(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "operations.go"), "package fixture\nfunc shared() (int, error) { return 0, nil }\n")
	file := filepath.Join(repo, "calls.go")
	before := "package fixture\nimport remote \"example.invalid/provider\"\nfunc local() error { return nil }\nfunc review() {\n _ = remote.Unknown()\n}\n"
	writeFixtureSource(t, file, before)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, before[:len(before)-2]+" _ = local()\n _, _ = shared()\n}\nfunc shadow() { shared := func() int { return 0 }; _ = shared() }\n")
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
		setting.Enabled = id == IgnoredError
		policy.Rules[Go][id] = setting
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete || len(report.Findings) != 2 || report.CheckedFiles != 1 {
		t.Fatalf("expected two proved errors and an unresolved call, got %s %+v (%v)", report.Status, report.Findings, err)
	}
	for i, finding := range report.Findings {
		if finding.RuleID != IgnoredError || finding.Symbol != "review" || finding.Range.StartLine != 6+i {
			t.Errorf("incorrect discarded result: %+v", finding)
		}
	}
}

func TestStaticGoOpaqueDiscardOccurrence(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	file := filepath.Join(repo, "repeat.go")
	writeFixtureSource(t, file, "package fixture\nfunc repeat(value Worker) { _ = value.Check() }\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, file, "package fixture\ntype Worker struct{}\nfunc (Worker) Check() error { return nil }\nfunc repeat(value Worker) {\n _ = value.Check()\n _ = value.Check()\n}\n")
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	result, err := selection.Analyze(t.Context(), DefaultPolicy())
	if err != nil || result.Status != Partial || len(result.Findings) != 1 || result.Findings[0].RuleID != IgnoredError || result.Findings[0].Range.StartLine != 6 {
		t.Fatalf("one old opaque call should match one Head occurrence: %+v (%v)", result.Findings, err)
	}
}
