package cli

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

const longGoMatchingFunction = `func stable(x int) int {
	x += 1
	x += 2
	x += 3
	x += 4
	x += 5
	x += 6
	x += 7
	x += 8
	x += 9
	x += 10
	return x
}
`

func TestStaticGoMatchingRetainedNameAndCopy(t *testing.T) {
	const header = "package sample\n\n"
	const anchor = "const anchor = true\n\n"
	old := longGoMatchingFunction
	copied := strings.Replace(old, "func stable", "func copyStable", 1)
	grown := strings.Replace(old, "\treturn x", "\tx += 11\n\treturn x", 1)
	code, result := staticGoMatchingReview(t,
		map[string]string{"old.go": header + anchor + old},
		map[string]string{"old.go": header + anchor + copied, "separate.go": header + grown})
	if code != 0 || result.Status != staticanalysis.Complete || len(result.Findings) != 3 {
		t.Fatalf("expected two length findings and a copied block, got exit %d, status %s, findings %+v", code, result.Status, result.Findings)
	}
	copyFinding, copiedBlock, growth := result.Findings[0], result.Findings[1], result.Findings[2]
	if copyFinding.RuleID != staticanalysis.MaxFunctionLines || copyFinding.Path != "old.go" || copyFinding.Symbol != "copyStable" ||
		copyFinding.Base != nil || copyFinding.Head == nil || *copyFinding.Head != 13 || copyFinding.Delta != nil {
		t.Fatalf("copied function must be new: %+v", copyFinding)
	}
	if copiedBlock.RuleID != staticanalysis.DuplicateCodeBlocks || copiedBlock.Path != "old.go" ||
		copiedBlock.Range.StartLine != 6 || copiedBlock.Head == nil || *copiedBlock.Head != 10 ||
		len(copiedBlock.Related) != 1 || copiedBlock.Related[0].Path != "separate.go" || copiedBlock.Related[0].Range.StartLine != 4 {
		t.Fatalf("copied block must refer to the moved original: %+v", copiedBlock)
	}
	if growth.RuleID != staticanalysis.MaxFunctionLines || growth.Path != "separate.go" || growth.Symbol != "stable" ||
		growth.Base == nil || *growth.Base != 13 || growth.Head == nil || *growth.Head != 14 || growth.Delta == nil || *growth.Delta != 1 {
		t.Fatalf("moved original must compare against Base: %+v", growth)
	}
}

func TestStaticGoMatchingUnavailableHead(t *testing.T) {
	const header = "package sample\n\n"
	original := header + longGoMatchingFunction
	copied := header + strings.Replace(longGoMatchingFunction, "func stable", "func copyStable", 1)
	for _, tc := range []struct {
		name, head, originReason, copyStatus string
		exit                                 int
	}{
		{"oversized", original + "\n// " + strings.Repeat("x", 4<<20) + "\n", "source_unavailable", "limited", 3},
		{"binary", "\x00binary\n", "binary_source", "limited", 3},
		{"lfs", "version https://git-lfs.github.com/spec/v1\noid sha256:" + strings.Repeat("a", 64) + "\nsize 123\n", "external_lfs_source", "limited", 3},
		{"invalid syntax", header + "func stable(\n", "go_syntax_incomplete", "limited", 3},
		{"body removed", header + "const anchor = true\n", "", "passed", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, result := staticGoMatchingReview(t,
				map[string]string{"origin.go": original},
				map[string]string{"origin.go": tc.head, "copy.go": copied})
			if code != tc.exit || len(result.Findings) != 0 {
				t.Errorf("unexpected findings or exit %d: %+v", code, result.Findings)
			}
			if len(result.Coverage) != 2 || result.Coverage[0].Path != "copy.go" || result.Coverage[1].Path != "origin.go" {
				t.Fatalf("unexpected coverage: %+v", result.Coverage)
			}
			if result.Coverage[1].Reason != tc.originReason {
				t.Errorf("origin coverage = %+v, want reason %q", result.Coverage[1], tc.originReason)
			}
			for _, rule := range result.Coverage[0].Rules {
				if rule.RuleID == staticanalysis.MaxFunctionLines {
					if rule.Status != tc.copyStatus {
						t.Errorf("copy coverage = %+v, want %q", rule, tc.copyStatus)
					}
					return
				}
			}
			t.Errorf("function-lines coverage missing: %+v", result.Coverage[0])
		})
	}
}

func staticGoMatchingReview(t *testing.T, before, after map[string]string) (int, staticanalysis.Result) {
	t.Helper()
	repo := staticTestRepositoryPair(t, before, after)
	cwd := t.TempDir()
	writeStaticTestConfig(t, cwd, "max_function_lines = 8\n")
	code, out, stderr := runStaticTestCLI(t, cwd, "review", "--mode", "static", "--repo", repo, "--base", "HEAD^")
	if stderr != "" {
		t.Fatalf("static analysis exit %d: %s", code, stderr)
	}
	var result staticanalysis.Result
	if err := json.Unmarshal(out, &result); err != nil {
		t.Fatal(err)
	}
	return code, result
}

func TestMovedFunctionFormattingGate(t *testing.T) {
	const core = "package sample\n"
	const moved = "func moved() int {  \n return 1\n}\n"
	for _, keep := range []bool{false, true} {
		name, expected, wantCalls := "move", 0, int32(1)
		if keep {
			name, expected, wantCalls = "copy", 10, 0
		}
		t.Run(name, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)
			writeStaticTestConfig(t, cwd, "severity.trailing_whitespace = 'warning'\n")
			cfg, calls := staticLocalProvider(t)
			old := map[string]string{"old.go": core + "func keepOld() {}\n" + moved, "new.go": core + "func keepNew() {}\n"}
			next := map[string]string{"old.go": core + "func keepOld() {}\n", "new.go": old["new.go"] + moved}
			if keep {
				old["old.go"] = strings.ReplaceAll(old["old.go"], "func moved", "func original")
				next["old.go"] = old["old.go"]
			}
			repo := staticTestRepositoryPair(t, old, next)
			code, _, diagnostic := invokeStaticWorkflow(t, "review", "--repo", repo, "--base", "HEAD^",
				"--config", cfg, "--stop-before-ai-on", "warning")
			if code != expected || calls.Load() != wantCalls {
				t.Fatalf("exit %d, HTTP %d, diagnostic %q", code, calls.Load(), diagnostic)
			}
		})
	}
}
