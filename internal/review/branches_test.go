package review

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestListReviewBranches(t *testing.T) {
	d := filepath.Join(t.TempDir(), "repo \t\n")
	if err := os.Mkdir(d, 0700); err != nil {
		t.Fatal(err)
	}
	gitTest(t, d, "init", "-q")
	if err := os.WriteFile(filepath.Join(d, "a"), []byte("one\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "first")
	sha := gitTest(t, d, "rev-parse", "HEAD")
	gitTest(t, d, "branch", "feature")
	gitTest(t, d, "update-ref", "refs/remotes/origin/feature", sha)
	gitTest(t, d, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/feature")
	if err := os.Mkdir(filepath.Join(d, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	root, branches, err := ListReviewBranches(context.Background(), filepath.Join(d, "sub"))
	if err != nil {
		t.Fatal(err)
	}
	wantRoot, err := filepath.EvalSymlinks(d)
	if err != nil {
		t.Fatal(err)
	}
	if root != wantRoot || len(branches) != 3 {
		t.Fatalf("root %q branches %+v", root, branches)
	}
	current := 0
	for _, b := range branches {
		if b.Current {
			current++
		}
		if b.SHA != sha {
			t.Fatalf("unexpected SHA: %+v", b)
		}
		if b.Ref == "refs/remotes/origin/HEAD" {
			t.Fatal("symbolic alias included")
		}
	}
	if current != 1 {
		t.Fatalf("current branches: %d", current)
	}
	gitTest(t, d, "checkout", "--detach", "-q", sha)
	_, branches, err = ListReviewBranches(context.Background(), d)
	if err != nil || !branches[0].Current || branches[0].Name != "HEAD (detached)" {
		t.Fatalf("detached: %+v %v", branches, err)
	}
}

func TestListReviewBranchesEmptyAndOutsideRepository(t *testing.T) {
	d := t.TempDir()
	if _, _, err := ListReviewBranches(context.Background(), d); err == nil {
		t.Fatal("expected an error outside a repository")
	}
	gitTest(t, d, "init", "-q")
	_, branches, err := ListReviewBranches(context.Background(), d)
	if err != nil || len(branches) != 0 {
		t.Fatalf("empty repository: %+v %v", branches, err)
	}
}

func TestListReviewBranchesPinsSelectedCommit(t *testing.T) {
	d := t.TempDir()
	gitTest(t, d, "init", "-q")
	if err := os.WriteFile(filepath.Join(d, "a"), []byte("first\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "first")
	_, branches, err := ListReviewBranches(context.Background(), d)
	if err != nil || len(branches) != 1 {
		t.Fatalf("branches: %+v %v", branches, err)
	}
	old := branches[0].SHA
	if err := os.WriteFile(filepath.Join(d, "a"), []byte("second\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, d, "commit", "-qam", "second")
	s, err := Prepare(context.Background(), PrepareOptions{Repository: d, Base: old, Head: branches[0].SHA})
	if err != nil || s.HeadSha != old || s.BaseSha != old {
		t.Fatalf("selected SHA changed: %+v %v", s, err)
	}
}
