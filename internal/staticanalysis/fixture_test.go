package staticanalysis

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const movedSource = "package example\n\nfunc keptAfterRename() string { return \"unchanged\" }\n"

func TestStaticGoFixtures(t *testing.T) {
	for _, revision := range []string{"base", "head"} {
		t.Run(revision, func(t *testing.T) {
			files := token.NewFileSet()
			sample, err := parser.ParseFile(files, filepath.Join("testdata", "go", "comparison", revision, "sample.go"), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			moved, err := parser.ParseFile(files, "renamed.go", movedSource, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			cfg := types.Config{}
			if _, err := cfg.Check("example", files, []*ast.File{sample, moved}, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("recovery", func(t *testing.T) {
		path := filepath.Join("testdata", "go", "recovery", "head", "broken.go")
		source, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.AllErrors|parser.SkipObjectResolution)
		if err == nil || source == nil {
			t.Fatalf("expected a partial syntax tree and error: %v", err)
		}
		for _, declaration := range source.Decls {
			if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == "recovered" {
				return
			}
		}
		t.Fatal("partial syntax tree lost the declaration following the error")
	})
}

func TestStaticFixtureSnapshots(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	languages := []string{"go", "java", "csharp", "rust", "typescript", "javascript", "unknown"}
	baseSources := writeComparisonSources(t, repo, "base", languages)
	oldPath := filepath.Join(repo, "old.go")
	writeFixtureSource(t, oldPath, movedSource)
	baseSHA := commitFixture(t, repo, "base")

	writeComparisonSources(t, repo, "head", []string{"unknown"})
	unknownSHA := commitFixture(t, repo, "unknown language only")
	headSources := writeComparisonSources(t, repo, "head", languages)
	if err := os.Rename(oldPath, filepath.Join(repo, "moved.go")); err != nil {
		t.Fatal(err)
	}
	headSHA := commitFixture(t, repo, "mixed head")
	options := review.PrepareOptions{Repository: repo, Base: baseSHA, Head: headSHA}
	mixed, err := review.Prepare(t.Context(), options)
	if err != nil {
		t.Fatal(err)
	}
	if err = review.ValidateSnapshotContext(t.Context(), mixed); err != nil {
		t.Fatal(err)
	}
	if mixed.BaseSha != baseSHA || mixed.StartSha != baseSHA || mixed.HeadSha != headSHA || !mixed.IsComplete {
		t.Fatalf("unexpected mixed snapshot identity or coverage: base=%s start=%s head=%s complete=%t", mixed.BaseSha, mixed.StartSha, mixed.HeadSha, mixed.IsComplete)
	}
	baseSources["old.go"] = movedSource
	headSources["moved.go"] = movedSource
	if len(mixed.Files) != len(headSources) {
		t.Fatalf("mixed snapshot has %d files, want %d", len(mixed.Files), len(headSources))
	}
	for _, file := range mixed.Files {
		wantBase, baseOK := baseSources[file.OldPath]
		wantHead, headOK := headSources[file.NewPath]
		if !baseOK || !headOK || file.Base == nil || file.Head == nil || file.Base.Content != wantBase || file.Head.Content != wantHead {
			t.Fatalf("unexpected committed sources for %s -> %s", file.OldPath, file.NewPath)
		}
		if file.NewPath == "moved.go" && (file.Operation != "R" || file.OldPath != "old.go" || len(file.ChangedLines) != 0) {
			t.Fatalf("unchanged rename lost: %+v", file)
		}
	}

	unknown, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: baseSHA, Head: unknownSHA})
	if err != nil {
		t.Fatal(err)
	}
	changed := 0
	for _, file := range unknown.Files {
		if file.Operation == "context" {
			continue
		}
		changed++
		if file.NewPath != "unknown.py" || file.SkipReason != "" || file.Head == nil || file.Head.Content != headSources["unknown.py"] {
			t.Fatalf("unexpected change in unknown-language snapshot: %+v", file)
		}
	}
	if !unknown.IsComplete || changed != 1 {
		t.Fatalf("unknown-language snapshot complete=%t with %d changed files, want complete with one change", unknown.IsComplete, changed)
	}
	const dirty = "uncommitted source\n"
	dirtyPath := filepath.Join(repo, "sample.go")
	writeFixtureSource(t, dirtyPath, dirty)
	writeFixtureSource(t, filepath.Join(repo, "only-on-disk.go"), dirty)

	configFixtures, err := filepath.Abs("testdata/config")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"missing", "empty", "partial", "invalid"} {
		t.Run(scenario, func(t *testing.T) {
			cwd := t.TempDir()
			if scenario != "missing" {
				if err := os.CopyFS(cwd, os.DirFS(filepath.Join(configFixtures, scenario))); err != nil {
					t.Fatal(err)
				}
			}
			t.Chdir(cwd)
			got, err := review.Prepare(t.Context(), options)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, mixed) {
				t.Fatalf("pinned snapshot changed with a dirty worktree and %s config: got manifest %s, want %s", scenario, got.ManifestSha256, mixed.ManifestSha256)
			}
		})
	}
	content, err := os.ReadFile(dirtyPath)
	if err != nil || string(content) != dirty {
		t.Fatalf("working tree did not keep its uncommitted source: %q, %v", content, err)
	}
}

func writeComparisonSources(t *testing.T, repo, revision string, languages []string) map[string]string {
	t.Helper()
	sources := make(map[string]string, len(languages))
	for _, language := range languages {
		dir := filepath.Join("testdata", language, "comparison", revision)
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			name := file.Name()
			content, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if _, exists := sources[name]; exists {
				t.Fatalf("fixture paths must be unique in a mixed repository: %s", name)
			}
			sources[name] = string(content)
			writeFixtureSource(t, filepath.Join(repo, name), sources[name])
		}
	}
	return sources
}

func writeFixtureSource(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func commitFixture(t *testing.T, repo, label string) string {
	t.Helper()
	fixtureGit(t, repo, "add", "--all")
	fixtureGit(t, repo, "commit", "-qm", label)
	return fixtureGit(t, repo, "rev-parse", "HEAD")
}

func fixtureGit(t *testing.T, repo string, args ...string) string {
	t.Helper()
	options := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.autocrlf=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}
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

func pinnedStructuralResult(t *testing.T, before, after map[string]string, policy Policy) Result {
	t.Helper()
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	for path, source := range before {
		writeFixtureSource(t, filepath.Join(repo, path), source)
	}
	fixtureGit(t, repo, "add", "--all")
	fixtureGit(t, repo, "commit", "--allow-empty", "-qm", "base")
	base := strings.TrimSpace(fixtureGit(t, repo, "rev-parse", "HEAD"))
	for path := range before {
		if _, exists := after[path]; !exists {
			if err := os.Remove(filepath.Join(repo, path)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for path, source := range after {
		writeFixtureSource(t, filepath.Join(repo, path), source)
	}
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil {
		t.Fatal(err)
	}
	return result
}
