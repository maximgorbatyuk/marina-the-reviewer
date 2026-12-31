package cli

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/reviewoutput"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func TestStaticMixedReviewAcceptance(t *testing.T) {
	cwd := t.TempDir()
	repo, base, head := mixedReviewFixture(t, cwd)
	sentinel := filepath.Join(cwd, "unexpected-execution")
	t.Setenv("MTR_MIXED_SENTINEL", sentinel)

	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Messages []struct{ Content string }
		}
		var input struct {
			BaseSha, HeadSha string
			Batch            struct{ Blocks []struct{ ID string } }
		}
		if r.Method != http.MethodPost || r.URL.Path == "/unexpected-fetch" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			http.Error(w, "could not read request", http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal(body, &request); err != nil || len(request.Messages) < 2 {
			t.Errorf("invalid provider envelope: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil || len(input.Batch.Blocks) == 0 {
			t.Errorf("invalid provider input: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		prompt := request.Messages[1].Content
		if strings.Contains(prompt, "StaticReviewResult") || strings.Contains(prompt, "policySha256") ||
			strings.Contains(prompt, "DUPLICATE_METHODS") || strings.Contains(prompt, "UNPINNED_SOURCE_MARKER") ||
			input.BaseSha != base || input.HeadSha != head {
			t.Error("provider input included non-pinned evidence or static report data")
		}
		mu.Lock()
		requests = append(requests, string(body))
		mu.Unlock()
		ids := make([]string, 0, len(input.Batch.Blocks))
		for _, block := range input.Batch.Blocks {
			ids = append(ids, block.ID)
		}
		content, err := json.Marshal(map[string]any{
			"checkedBlockIds": ids, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": []any{},
		})
		if err != nil {
			t.Error(err)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
			"message": map[string]string{"content": string(content)}, "finish_reason": "stop",
		}}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	mixedGit(t, repo, "remote", "add", "origin", server.URL+"/unexpected-fetch")
	config := filepath.Join(cwd, "provider.json")
	t.Setenv("MTR_MIXED_LOCAL_TOKEN", "synthetic-local-token")
	writeMixedFile(t, config, `{"version":1,"routing":{"primary":"local"},"profiles":{"local":{"baseUrl":"`+server.URL+`","model":"fixture","apiKeyEnv":"MTR_MIXED_LOCAL_TOKEN","contextLength":65536}}}`, 0600)

	before := mixedRepoState(t, repo)
	pins := []string{"--repo", repo, "--base-sha", base, "--start-sha", base, "--head-sha", head}
	prepare := append([]string{"prepare"}, pins...)
	code, raw, diagnostic := runStaticTestCLI(t, cwd, prepare...)
	if code != 0 {
		t.Fatalf("prepare exit %d: %s", code, diagnostic)
	}
	var snapshot engine.Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		t.Fatal(err)
	}
	operations := map[string]string{}
	for _, file := range snapshot.Snapshot.Files {
		operations[file.NewPath] = file.Operation
	}
	for path, want := range map[string]string{"renamed.rs": "R", "Removed.java": "D", "context.go": "context"} {
		if operations[path] != want {
			t.Errorf("%s operation is %q, want %q", path, operations[path], want)
		}
	}

	// An unavailable provider configuration makes accidental AI setup in static mode visible.
	staticArgs := append([]string{"review", "--mode", "static", "--config", filepath.Join(cwd, "missing-provider.json")}, pins...)
	code, raw, diagnostic = runStaticTestCLI(t, cwd, staticArgs...)
	if code != 3 || diagnostic != "" {
		t.Fatalf("static exit %d: %s", code, diagnostic)
	}
	assertNativeSchema(t, raw)
	static := decodeStaticTestResult(t, raw)
	if static.Static.Status != staticanalysis.Partial || testValue(static.Revision.ManifestSha256) != snapshot.Snapshot.ManifestSha256 {
		t.Fatal("unexpected static report status or identity")
	}
	assertMixedCoverage(t, static)
	mu.Lock()
	if len(requests) != 0 {
		t.Error("static review called the provider")
	}
	mu.Unlock()

	var batchCounts []int
	for _, budget := range []string{"16000", "65536"} {
		modes := map[string][]string{}
		for _, mode := range []string{"ai", "all"} {
			args := append([]string{"review", "--mode", mode, "--config", config, "--no-fallback", "--context-length", budget, "--max-output-tokens", "512"}, pins...)
			code, output, diagnostic := runStaticTestCLI(t, cwd, args...)
			result := decodeNativeTest(t, output)
			if string(result.Mode) != mode || result.AI == nil || mode == "all" && code != 3 || mode == "ai" && code != 0 && code != 3 {
				t.Fatalf("%s mode at budget %s: exit %d: %s", mode, budget, code, diagnostic)
			}
			if mode == "all" && (!reflect.DeepEqual(result.Static, static.Static) ||
				!reflect.DeepEqual(result.StaticFindings, static.StaticFindings)) {
				t.Errorf("all and static reports differ at budget %s", budget)
			}
			ai := result.AI
			if ai.Status == "failed" || len(ai.Result.CheckedBlockIDs) == 0 {
				t.Fatalf("%s mode did not review source at budget %s: status %s, diagnostics %s", mode, budget, ai.Status, diagnostic)
			}
			mu.Lock()
			modes[mode] = requests
			requests = nil
			mu.Unlock()
			slices.Sort(modes[mode])
		}
		if len(modes["ai"]) == 0 || !slices.Equal(modes["ai"], modes["all"]) {
			t.Fatalf("provider requests differ between ai and all at budget %s", budget)
		}
		if !slices.ContainsFunc(modes["ai"], func(request string) bool { return strings.Contains(request, "fun selected() = true") }) {
			t.Errorf("the unsupported Kotlin file did not reach the provider at budget %s", budget)
		}
		batchCounts = append(batchCounts, len(modes["ai"]))
	}
	if batchCounts[0] <= batchCounts[1] {
		t.Errorf("the smaller budget did not split the review: %v", batchCounts)
	}
	t.Logf("provider request counts at the small and large budgets: %v", batchCounts)
	if after := mixedRepoState(t, repo); !maps.Equal(before, after) {
		t.Error("review modified the repository or working tree")
	}
	if _, err := os.Lstat(sentinel); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("repository hook, filter, or build command ran: %v", err)
	}
}

func assertMixedCoverage(t *testing.T, result reviewoutput.Result) {
	t.Helper()
	coverage := make(map[string]reviewoutput.FileCoverage)
	languages := make(map[staticanalysis.Language]bool)
	for _, file := range result.Static.Coverage {
		coverage[file.Path] = file
		if len(file.Rules) > 0 {
			languages[staticanalysis.Language(testValue(file.Language))] = true
		}
	}
	if len(languages) != 6 {
		t.Errorf("wanted six languages with rule coverage, got %v", languages)
	}
	for path, reason := range map[string]string{"notes.kt": "unsupported_language", "Removed.java": "deleted_source", "binary.go": "binary_source"} {
		file := coverage[path]
		if testValue(file.Reason) != reason || len(file.Rules) != 0 {
			t.Errorf("%s: expected no applicable checks and reason %s, got %+v", path, reason, file)
		}
	}
	broken := coverage["broken.go"]
	if testValue(broken.Language) != string(staticanalysis.Go) || broken.Status != "limited" ||
		!slices.ContainsFunc(broken.Rules, func(rule reviewoutput.RuleCoverage) bool {
			return rule.RuleID == staticanalysis.MaxFileLines && rule.Status == "limited"
		}) {
		t.Errorf("malformed supported source lacks limited parser coverage: %+v", broken)
	}
	if !slices.ContainsFunc(coverage["Sample.java"].Rules, func(rule reviewoutput.RuleCoverage) bool {
		return rule.RuleID == staticanalysis.MaxReferencedTypes && rule.Status == "limited" &&
			slices.ContainsFunc(rule.Limitations, func(detail staticanalysis.RuleLimitation) bool {
				return detail.Revision == "head" && detail.Path == "Sample.java" &&
					detail.Symbol == "Sample" && detail.Dependency == "external.api.Missing"
			})
	}) {
		t.Error("native coverage lost the unresolved Java dependency")
	}
	if !slices.ContainsFunc(result.StaticFindings, func(f reviewoutput.Finding) bool {
		return testValue(f.RuleID) == string(staticanalysis.DuplicateMethods) && testValue(f.Location.Path) == "sample.go" &&
			slices.ContainsFunc(f.Location.Related, func(r reviewoutput.Position) bool { return testValue(r.Path) == "context.go" })
	}) {
		t.Error("wanted the new method copy related to its unchanged source")
	}
	if !slices.ContainsFunc(result.StaticFindings, func(f reviewoutput.Finding) bool {
		return testValue(f.RuleID) == string(staticanalysis.MaxLineLength) && testValue(f.Location.Path) == "sample.go" &&
			testValue(f.Location.Head.Range.StartColumn) == 121 && testValue(f.Location.Head.Range.EndColumn) == 134
	}) {
		t.Error("wanted Unicode line-length evidence in character columns")
	}
}

func mixedReviewFixture(t *testing.T, cwd string) (string, string, string) {
	t.Helper()
	repo := staticTestRepository(t, map[string]string{
		"context.go":     "package sample\nfunc original() int { return 231 }\n",
		"Removed.java":   "class Removed { int removed() { return 95; } }\n",
		"original.rs":    "pub fn moved() -> usize {\n    let count = 11;\n    if count > 8 {\n        count + 6\n    } else {\n        count + 4\n    }\n}\n",
		"stable.ts":      "export function stable(): string { return \"shared literal\"; }\n",
		".gitattributes": "*.go filter=mixedfixture diff=mixedfixture\n",
	})
	base := mixedGit(t, repo, "rev-parse", "HEAD")
	mixedGit(t, repo, "mv", "original.rs", "renamed.rs")
	mixedGit(t, repo, "rm", "--quiet", "Removed.java")

	var expanded strings.Builder
	for i := range 70 {
		expanded.WriteString("// Fixture row " + strconv.Itoa(i) + " gives the model enough changed source to split the smaller budget.\n")
	}
	for name, data := range map[string]string{
		"sample.go":   "package sample\n// " + strings.Repeat("é", 130) + "\n" + expanded.String() + "func copied() int { return 231 }\n",
		"Sample.java": expanded.String() + "import external.api.Missing;\nclass Sample { Missing value; int calculate() { return 84; } }\n",
		"Sample.cs":   expanded.String() + "class Sample { int Calculate() { return 85; } }\n",
		"small.ts":    expanded.String() + "export function message(): string { return \"shared literal\"; }\n",
		"small.mjs":   expanded.String() + "export function message() { return \"a separate literal\"; }\n",
		"broken.go":   "package sample\nfunc unfinished(\n",
		"binary.go":   "binary\x00data",
		"notes.kt":    "// TODO " + strings.Repeat("x", 135) + "\nfun selected() = true\n",
	} {
		writeMixedFile(t, filepath.Join(repo, name), data, 0600)
	}
	script := "#!/bin/sh\n: > \"$MTR_MIXED_SENTINEL\"\ncat\n"
	writeMixedFile(t, filepath.Join(repo, "build.sh"), script, 0700)
	mixedGit(t, repo, "add", "--all")
	mixedGit(t, repo, "commit", "-qm", "mixed head")
	head := mixedGit(t, repo, "rev-parse", "HEAD")
	hooks := filepath.Join(cwd, "hooks")
	if err := os.Mkdir(hooks, 0700); err != nil {
		t.Fatal(err)
	}
	writeMixedFile(t, filepath.Join(hooks, "post-checkout"), script, 0700)
	writeMixedFile(t, filepath.Join(hooks, "post-merge"), script, 0700)
	mixedGit(t, repo, "config", "core.hooksPath", hooks)
	mixedGit(t, repo, "config", "filter.mixedfixture.clean", "sh ./build.sh")
	mixedGit(t, repo, "config", "filter.mixedfixture.smudge", "sh ./build.sh")
	mixedGit(t, repo, "config", "diff.mixedfixture.textconv", "sh ./build.sh")
	writeMixedFile(t, filepath.Join(repo, "sample.go"), "package sample\n// UNPINNED_SOURCE_MARKER\n", 0600)
	writeMixedFile(t, filepath.Join(repo, "untracked.go"), "package sample\n// UNPINNED_SOURCE_MARKER\n", 0600)
	return repo, base, head
}

func mixedRepoState(t *testing.T, repo string) map[string]string {
	t.Helper()
	state := map[string]string{"HEAD and refs": mixedGit(t, repo, "show-ref", "--head")}
	for _, path := range []string{".git/index", ".git/config"} {
		data, err := os.ReadFile(filepath.Join(repo, path))
		if err != nil {
			t.Fatal(err)
		}
		state[path] = string(data)
	}
	err := filepath.WalkDir(repo, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path == filepath.Join(repo, ".git") {
				return filepath.SkipDir
			}
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		state[path] = info.Mode().String() + string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func mixedGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	options := []string{"--no-optional-locks", "-c", "core.hooksPath=/dev/null", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}
	cmd := exec.CommandContext(t.Context(), "git", append(options, args...)...)
	cmd.Dir = repo
	for _, value := range os.Environ() {
		if !strings.HasPrefix(value, "GIT_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, output)
	}
	return strings.TrimSpace(string(output))
}

func writeMixedFile(t *testing.T, path, content string, mode fs.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}
