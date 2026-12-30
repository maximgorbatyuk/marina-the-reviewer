package staticanalysis

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticGoPinnedPackageTypes(t *testing.T) {
	before := map[string]string{
		goModuleFile:                   moduleDeclaration,
		"nested/go.mod":                moduleDeclaration,
		"nested/worker/alternative.go": "package service; type Flag = int\n",
		"worker/types.go": `package service
type Flag = bool
type Status struct{}
type Result = Status
type Job struct{ delegate }
type delegate struct{}
func (delegate) Close() error { return nil }
func Open() *Job { return nil }
`,
	}
	for _, tc := range []struct {
		name, declaration string
		rule              RuleID
		threshold, count  int
	}{
		{"boolean alias", "func run(a, b service.Flag) {}", MaxBooleanParameters, 1, 1},
		{"aliased type", "type Holder struct { result service.Result }", MaxReferencedTypes, 0, 1},
		{"promoted error method", "func run() { service.Open().Close() }", IgnoredError, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := goEvidencePolicy(tc.rule)
			setting := policy.Rule(Go, tc.rule)
			setting.Threshold = tc.threshold
			policy.Rules[Go][tc.rule] = setting
			source := evidencePackage + "import \"example.invalid/review/worker\"\n" + tc.declaration + "\n"
			report := pinnedGoTypeResult(t, before, source, policy)
			assertStaticGoEvidence(t, report, tc.rule, "", tc.count)
		})
	}
}

func TestStaticGoDiscardCannotUseTestOnlyFunction(t *testing.T) {
	before := map[string]string{"worker_test.go": evidencePackage + "func check() error { return nil }\n"}
	report := pinnedGoTypeResult(t, before, evidencePackage+"func run() { _ = check() }\n", goEvidencePolicy(IgnoredError))
	assertStaticGoEvidence(t, report, IgnoredError, discardUnverified, 0)
}

func pinnedGoTypeResult(t *testing.T, before map[string]string, source string, policy Policy) Result {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	for name, content := range before {
		filename := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			t.Fatal(err)
		}
		writeFixtureSource(t, filename, content)
	}
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, filepath.Join(repo, goEvidencePath), source)
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{
		Repository: repo, Base: base, Head: commitFixture(t, repo, "head"),
	})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func TestStaticGoBooleanTypeParameterConstraints(t *testing.T) {
	for _, test := range []struct {
		name, declaration, reason string
		booleans                  int
	}{
		{
			name:        "required method",
			declaration: "func run[T interface{ Print() }](first, second T) {}",
		},
		{
			name: "embedded required method with boolean underlying type",
			declaration: "type Printer interface{ Print() }; " +
				"type Flag interface{ ~bool; Printer }; func run[T Flag](first, second T, a, b bool) {}",
			booleans: 2,
		},
		{
			name: "generic receiver",
			declaration: "type Queue[T interface{ Size() int }] struct{}; " +
				"func (Queue[Item]) push(first, second Item, a, b bool) {}",
			booleans: 2,
		},
		{
			name:        "unconstrained",
			declaration: "func run[T any](first, second T, a, b bool) {}",
			reason:      booleanUnverified,
			booleans:    2,
		},
		{
			name:        "union admits builtin bool",
			declaration: "func run[T interface{ bool | int }](first, second T) {}",
			reason:      booleanUnverified,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := evidencePackage + test.declaration + "\n"
			before := map[string]string{goModuleFile: moduleDeclaration}
			report := pinnedGoTypeResult(t, before, source, goEvidencePolicy(MaxBooleanParameters))
			findings := 0
			if test.booleans > 0 {
				findings = 1
			}
			assertStaticGoEvidence(t, report, MaxBooleanParameters, test.reason, findings)
			if findings != 0 && len(report.Findings) == findings {
				if count := report.Findings[0].Head; count == nil || *count != test.booleans {
					t.Errorf("boolean count = %v, want %d", count, test.booleans)
				}
			}
		})
	}
}
