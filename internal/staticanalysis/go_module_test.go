package staticanalysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const (
	moduleBase = "module metadata"
	moduleHead = "import package"
)

func TestGoMissingModuleRetainsTechnicalLimit(t *testing.T) {
	repo := newFixtureRepository(t)
	module := "module fixture.invalid/service\n\n// " + strings.Repeat("padding ", 32)
	writeFixtureSource(t, filepath.Join(repo, goModuleFile), module)
	base := commitFixture(t, repo, moduleBase)
	src := "package local\nimport sub \"fixture.invalid/service/sub\"\nfunc check(){sub.Run()}\n"
	writeFixtureSource(t, filepath.Join(repo, "call.go"), src)
	head := commitFixture(t, repo, moduleHead)
	for _, limit := range []int64{128, 1024} {
		checkModuleCoverage(t, repo, goModuleCheck{base, head, limit, IgnoredError, Partial})
	}
}

func TestGoLinkedModuleIsUnavailable(t *testing.T) {
	repo := newFixtureRepository(t)
	writeFixtureSource(t, filepath.Join(repo, "module.txt"), "module fixture.invalid/linked\n")
	if err := os.Symlink("module.txt", filepath.Join(repo, goModuleFile)); err != nil {
		t.Fatal(err)
	}
	base := commitFixture(t, repo, moduleBase)
	src := "package local\nimport sub \"fixture.invalid/linked/sub\"\nfunc consume(){sub.Run()}\n"
	writeFixtureSource(t, filepath.Join(repo, "linked.go"), src)
	head := commitFixture(t, repo, moduleHead)
	checkModuleCoverage(t, repo, goModuleCheck{base, head, 1024, IgnoredError, Partial})
}

func TestGoMissingSiblingModulePreservesKnownTypes(t *testing.T) {
	repo := newFixtureRepository(t)
	for _, dir := range []string{"sibling", "decl"} {
		if err := os.Mkdir(filepath.Join(repo, dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeFixtureSource(t, filepath.Join(repo, goModuleFile), "module fixture.invalid/root\n")
	large := "module fixture.invalid/sibling\n// " + strings.Repeat("abc", 64)
	writeFixtureSource(t, filepath.Join(repo, "sibling", goModuleFile), large)
	writeFixtureSource(t, filepath.Join(repo, "decl", "decl.go"), "package decl\ntype Value struct{}\n")
	base := commitFixture(t, repo, moduleBase)
	src := "package local\nimport \"fixture.invalid/root/decl\"\ntype Holder struct{ decl.Value }\n"
	writeFixtureSource(t, filepath.Join(repo, "local.go"), src)
	head := commitFixture(t, repo, moduleHead)
	checkModuleCoverage(t, repo, goModuleCheck{base, head, 128, MaxReferencedTypes, Complete})
}

type goModuleCheck struct {
	base, head string
	limit      int64
	rule       RuleID
	want       Status
}

func checkModuleCoverage(t *testing.T, repo string, check goModuleCheck) {
	t.Helper()
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{
		Repository: repo, Base: check.base, Head: check.head, MaxFileBytes: check.limit,
	})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	report, err := selection.Analyze(t.Context(), goEvidencePolicy(check.rule))
	if err != nil {
		t.Fatal(err)
	}
	if report.Status != check.want {
		t.Errorf("go.mod limit %d: got %s, want %s", check.limit, report.Status, check.want)
	}
}

func goEvidencePolicy(active RuleID) Policy {
	policy := DefaultPolicy()
	for _, id := range RuleIDs() {
		rule := policy.Rule(Go, id)
		rule.Enabled = id == active
		if id == MaxDependenciesPerType || id == MaxReferencedTypes {
			rule.Threshold = 1
		}
		policy.Rules[Go][id] = rule
	}
	return policy
}

func TestGoExternalReferencesRetainProvenGrowth(t *testing.T) {
	const names = "type A struct{}; type B struct{}\n"
	const header = "package counts\n"
	const imported = header + "import out \"fixture.invalid/entity\"\n" + names
	const file = "types.go"
	head := map[string]string{file: imported + "type Holder struct{ A; B; v out.Value }\n"}
	for _, id := range []RuleID{MaxReferencedTypes, MaxDependenciesPerType} {
		policy := goEvidencePolicy(id)
		for _, tc := range []struct {
			name, base string
			count      int
		}{
			{"new declaration", "", 1},
			{"known prior", header + names + "type Holder struct{ A }\n", 1},
			{"unverified prior", imported + "type Holder struct{ A; v out.Value }\n", 0},
		} {
			t.Run(string(id)+"/"+tc.name, func(t *testing.T) {
				before := map[string]string{}
				if tc.base != "" {
					before[file] = tc.base
				}
				report := pinnedStructuralResult(t, before, head, policy)
				if report.Status != Complete || len(report.Findings) != tc.count {
					t.Fatalf("type comparison: status=%s findings=%d, want %d", report.Status, len(report.Findings), tc.count)
				}
				for _, rule := range report.Coverage[0].Rules {
					if rule.RuleID == id && !rule.EvidenceLimited {
						t.Errorf("missing external coverage for %s", id)
					}
				}
				for _, finding := range report.Findings {
					if finding.Head == nil || *finding.Head != 2 || finding.DeclaringType != "Holder" {
						t.Errorf("wrong count: %+v", finding)
					}
				}
			})
		}
	}
}
