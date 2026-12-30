package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func TestStaticExclusionsWithNoReadableSources(t *testing.T) {
	tests := []struct {
		name           string
		path           string
		config         string
		deleted        bool
		exit           int
		status         staticanalysis.Status
		resultReason   string
		coverageStatus string
		coverageReason string
	}{
		{name: "default vendor exclusion", path: "vendor/binary.go", status: staticanalysis.Skipped, resultReason: "excluded_sources", coverageStatus: "skipped", coverageReason: "vendor_source"},
		{name: "explicit vendor exclusion", path: "vendor/binary.go", config: "include_vendor = false\n", status: staticanalysis.Skipped, resultReason: "excluded_sources", coverageStatus: "skipped", coverageReason: "vendor_source"},
		{name: "included vendor", path: "vendor/binary.go", config: "include_vendor = true\n", exit: 3, status: staticanalysis.Partial, coverageStatus: "limited", coverageReason: "binary_source"},
		{name: "configured prefix", path: "build/binary.go", config: "exclude_path_prefixes = [\"build\"]\n", status: staticanalysis.Skipped, resultReason: "excluded_sources", coverageStatus: "skipped", coverageReason: "configured_source_exclusion"},
		{name: "ordinary binary", path: "binary.go", exit: 3, status: staticanalysis.Partial, coverageStatus: "limited", coverageReason: "binary_source"},
		{name: "unsupported ignores policy", path: "binary.xyz", config: "invalid = [", status: staticanalysis.Skipped, resultReason: "unsupported_language", coverageStatus: "skipped", coverageReason: "unsupported_language"},
		{name: "deletion ignores policy", path: "removed.go", config: "invalid = [", deleted: true, status: staticanalysis.Skipped, resultReason: "no_changed_sources", coverageStatus: "skipped", coverageReason: "deleted_source"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			repo := staticTestRepository(t, nil)
			path := filepath.Join(repo, test.path)
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			content := "\x00synthetic binary fixture\n"
			if test.deleted {
				content = "package sample\n"
			}
			if err := os.WriteFile(path, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			mixedGit(t, repo, "add", "--", test.path)
			mixedGit(t, repo, "commit", "-qm", "fixture")
			if test.deleted {
				mixedGit(t, repo, "rm", "--quiet", "--", test.path)
				mixedGit(t, repo, "commit", "-qm", "delete fixture")
			}
			cwd := t.TempDir()
			if test.config != "" {
				writeStaticTestConfig(t, cwd, test.config)
			}
			exit, output, diagnostic := runStaticTestCLI(t, cwd, "review", "--mode", "static", "--repo", repo, "--base", "HEAD^")
			if exit != test.exit || diagnostic != "" {
				t.Fatalf("review returned %d, want %d; diagnostic %q", exit, test.exit, diagnostic)
			}
			wire := decodeStaticTestResult(t, output)
			result := wire.Static
			wantPolicy := test.coverageReason != "unsupported_language" && test.coverageReason != "deleted_source"
			if (result.Policy != nil) != wantPolicy || (result.PolicySha256 != nil) != wantPolicy ||
				wantPolicy && testValue(result.PolicySha256) != staticanalysis.Policy(*result.Policy).Hash() {
				t.Errorf("unexpected policy for %s: %+v, %q", test.path, result.Policy, testValue(result.PolicySha256))
			}
			if result.Status != test.status || testValue(result.Reason) != test.resultReason || result.CheckedFiles != 0 ||
				len(result.Analyzers) != 0 || len(wire.StaticFindings) != 0 {
				t.Fatalf("unexpected report for a diff with no readable sources: %+v", result)
			}
			if len(result.Coverage) != 1 || result.Coverage[0].Status != test.coverageStatus || testValue(result.Coverage[0].Reason) != test.coverageReason {
				t.Fatalf("unexpected coverage: %+v", result.Coverage)
			}
		})
	}
}
