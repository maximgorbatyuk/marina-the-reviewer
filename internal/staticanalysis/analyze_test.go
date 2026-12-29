package staticanalysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticUnsupportedLanguage(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	long := strings.Repeat("x", 140) + " \n"
	writeFixtureSource(t, filepath.Join(repo, "out.go"), "package example\n// "+long)
	writeFixtureSource(t, filepath.Join(repo, "into.py"), "// distinct rename source "+long)
	writeFixtureSource(t, filepath.Join(repo, "deleted.rs"), "// removed source\n")
	base := commitFixture(t, repo, "base")
	for source, target := range map[string]string{"out.go": "out.py", "into.py": "into.java"} {
		if err := os.Rename(filepath.Join(repo, source), filepath.Join(repo, target)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(repo, "deleted.rs")); err != nil {
		t.Fatal(err)
	}
	writeFixtureSource(t, filepath.Join(repo, "unknown.py"), "# "+long+"\t \n\n\t")
	head := commitFixture(t, repo, "head")
	opts := review.PrepareOptions{Repository: repo, Base: base, Head: head}
	snapshot, err := review.Prepare(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	result, err := selection.Analyze(t.Context(), DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != Partial || result.CheckedFiles != 1 || len(result.Findings) != 0 || len(result.Coverage) != 4 {
		t.Fatalf("unexpected static coverage: %+v", result)
	}
	reasons := map[string]string{"deleted.rs": "deleted_source", "into.java": "java_base_unavailable", "out.py": "unsupported_language", "unknown.py": "unsupported_language"}
	for _, entry := range result.Coverage {
		if reason, ok := reasons[entry.Path]; !ok || reason != entry.Reason || entry.Path != "into.java" && len(entry.Rules) != 0 {
			t.Fatalf("incorrect coverage: %+v", entry)
		}
		if entry.Path == "into.java" && (len(entry.Rules) != len(RulesForLanguage(Java))+1 || entry.Rules[0].Status != "passed" || entry.Rules[4].Status != "limited") {
			t.Fatalf("incompatible Base affected text-only coverage: %+v", entry)
		}
	}
	snapshot.Files[0].NewPath = "tampered.go"
	if _, err := Select(t.Context(), snapshot); err == nil {
		t.Fatal("static analysis accepted a modified snapshot")
	}
}

func TestStaticSymlinkSource(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "main.go"), "package main\n")
	base := commitFixture(t, repo, "base")
	if err := os.Symlink("nonexistent-elsewhere", filepath.Join(repo, "link.go")); err != nil {
		t.Fatal(err)
	}
	head := commitFixture(t, repo, "link")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	result, err := selection.Analyze(t.Context(), DefaultPolicy())
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != Partial || result.CheckedFiles != 0 || len(result.Findings) != 0 || len(result.Coverage) != 1 || result.Coverage[0].Reason != "symbolic_link" {
		t.Fatalf("a symbolic link was treated as source: %+v", result)
	}
}
