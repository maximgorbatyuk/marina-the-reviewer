package review

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateNativeSnapshotRejectsCorruption(t *testing.T) {
	d := t.TempDir()
	gitTest(t, d, "init", "-q")
	if err := os.WriteFile(filepath.Join(d, "a.go"), []byte("base\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "base")
	base := gitTest(t, d, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(d, "a.go"), []byte("head\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "commit", "-qam", "head")
	s, e := Prepare(context.Background(), PrepareOptions{Repository: d, Base: base, ExactBase: true})
	if e != nil {
		t.Fatal(e)
	}
	if e = ValidateSnapshot(s); e != nil {
		t.Fatal(e)
	}
	for _, change := range []func(*Snapshot){func(s *Snapshot) { s.Version = 9 }, func(s *Snapshot) { s.Files[0].Head.Content = "bad" }, func(s *Snapshot) { s.Files[0].Head.Path = "other" }, func(s *Snapshot) { s.Files[0].Head.CommitSha = s.BaseSha }, func(s *Snapshot) { s.Files[0].ChangedLines[0].Line = 100 }, func(s *Snapshot) { s.ManifestSha256 = "bad" }, func(s *Snapshot) { s.HeadSha = "main" }} {
		var cloned Snapshot
		if e = json.Unmarshal(marshal(s), &cloned); e != nil {
			t.Fatal(e)
		}
		change(&cloned)
		if e = ValidateSnapshot(cloned); e == nil {
			t.Fatal("corrupt snapshot accepted")
		}
	}
}

func TestValidateSnapshotChangedLineBounds(t *testing.T) {
	for _, test := range []struct {
		content string
		line    int
		valid   bool
	}{
		{"first\r\nsecond", 2, true},
		{"first\r\nsecond", 3, false},
		{"first\r\nsecond\r\n", 3, true},
		{"first\r\nsecond\r\n", 4, false},
	} {
		snapshot := snapshotWithTestChanges(test.content, fmt.Sprintf("@@ -0,0 +%d,1 @@\n+second\n", test.line))
		err := ValidateSnapshotContext(t.Context(), snapshot)
		if (err == nil) != test.valid || err != nil && !strings.Contains(err.Error(), "outside its pinned source") {
			t.Errorf("content %q at line %d: valid=%t, err=%v", test.content, test.line, test.valid, err)
		}
	}
}

func BenchmarkValidateSnapshotChangedLines(b *testing.B) {
	for _, count := range []int{512, 4096} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			content := strings.Repeat("ordinary changed line\r\n", count)
			diff := fmt.Sprintf("@@ -0,0 +1,%d @@\n", count) + strings.Repeat("+ordinary changed line\r\n", count)
			snapshot := snapshotWithTestChanges(content, diff)
			b.ReportAllocs()
			for b.Loop() {
				if err := ValidateSnapshotContext(b.Context(), snapshot); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func snapshotWithTestChanges(content, diff string) Snapshot {
	base, head := strings.Repeat("a", 40), strings.Repeat("b", 40)
	const path = "sample.go"
	hunks, changed := parseDiff(diff)
	file := FileSnapshot{Operation: "A", OldPath: path, NewPath: path, Diff: diff, Hunks: hunks, ChangedLines: changed,
		Head: &SourceSnapshot{Path: path, Revision: Head, CommitSha: head, Content: content, Sha256: Hash(content)}}
	snapshot := Snapshot{Version: 1, BaseSha: base, StartSha: base, HeadSha: head, Files: []FileSnapshot{file}, IsComplete: true}
	snapshot.ManifestSha256 = snapshotManifest(snapshot)
	return snapshot
}
