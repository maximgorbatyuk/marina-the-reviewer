package review

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPrepareRecordsPinnedSymlinkSides(t *testing.T) {
	d := t.TempDir()
	target := filepath.Join(t.TempDir(), "outside.go")
	const targetBody = "package outside\n"
	if err := os.WriteFile(target, []byte(targetBody), 0600); err != nil {
		t.Fatal(err)
	}
	gitTest(t, d, "init", "-q")
	gitTest(t, d, "config", "core.symlinks", "true")
	gitTest(t, d, "config", "core.hooksPath", "/dev/null")
	writeSource := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(d, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	addLink := func(name, destination string) {
		t.Helper()
		if err := os.Symlink(destination, filepath.Join(d, name)); err != nil {
			t.Fatal(err)
		}
	}
	remove := func(name string) {
		t.Helper()
		if err := os.Remove(filepath.Join(d, name)); err != nil {
			t.Fatal(err)
		}
	}
	writeSource("plain.go", "package base\n")
	writeSource("to_link.go", "package regular\n")
	addLink("retarget.go", "prior.go")
	addLink("to_file.go", target)
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "base")
	base := gitTest(t, d, "rev-parse", "HEAD")
	writeSource("plain.go", "package head\n")
	addLink("added.go", target)
	remove("to_link.go")
	addLink("to_link.go", target)
	remove("retarget.go")
	addLink("retarget.go", target)
	remove("to_file.go")
	writeSource("to_file.go", "package regular\n")
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "head")
	head := gitTest(t, d, "rev-parse", "HEAD")
	remove("retarget.go")
	addLink("retarget.go", "dirty.go")

	snapshot, err := Prepare(t.Context(), PrepareOptions{Repository: d, Base: base, Head: head, ExactBase: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateSnapshotContext(t.Context(), snapshot); err != nil {
		t.Errorf("new snapshot does not validate: %v", err)
	}
	files := map[string]FileSnapshot{}
	for _, file := range snapshot.Files {
		files[file.NewPath] = file
	}
	for _, want := range []struct {
		name, operation    string
		base, head         string
		baseLink, headLink bool
	}{
		{"added.go", "A", "", target, false, true},
		{"retarget.go", "M", "prior.go", target, true, true},
		{"to_link.go", "T", "package regular\n", target, false, true},
		{"to_file.go", "T", target, "package regular\n", true, false},
		{"plain.go", "M", "package base\n", "package head\n", false, false},
	} {
		t.Run(want.name, func(t *testing.T) {
			file, exists := files[want.name]
			if !exists || file.Operation != want.operation {
				t.Fatalf("snapshot operation=%q, want %q", file.Operation, want.operation)
			}
			content := func(source *SourceSnapshot) string {
				if source == nil {
					return ""
				}
				return source.Content
			}
			if content(file.Base) != want.base || content(file.Head) != want.head {
				t.Fatalf("snapshot used unpinned contents: base=%q head=%q", content(file.Base), content(file.Head))
			}
			if want.operation == "T" && (len(file.ChangedLines) != 2 ||
				file.ChangedLines[0] != (ChangedLine{Revision: Base, Line: 1}) ||
				file.ChangedLines[1] != (ChangedLine{Revision: Head, Line: 1})) {
				t.Errorf("type change included lines outside its source: %+v", file.ChangedLines)
			}
			data, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(data, []byte(`"baseIsSymlink":true`)) != want.baseLink ||
				bytes.Contains(data, []byte(`"headIsSymlink":true`)) != want.headLink ||
				bytes.Contains(data, []byte(`"baseIsSymlink":false`)) ||
				bytes.Contains(data, []byte(`"headIsSymlink":false`)) {
				t.Errorf("expected base symlink=%t and head symlink=%t to be recorded only when true", want.baseLink, want.headLink)
			}
		})
	}
	if destination, err := os.Readlink(filepath.Join(d, "retarget.go")); err != nil || destination != "dirty.go" {
		t.Fatalf("working tree link changed: %q, %v", destination, err)
	}
	if data, err := os.ReadFile(target); err != nil || string(data) != targetBody {
		t.Fatalf("external target changed: %q, %v", data, err)
	}
}

func TestPrepareClassifiesExternalAndBinaryChanges(t *testing.T) {
	d := t.TempDir()
	gitTest(t, d, "init", "-q")
	for name, content := range map[string]string{"old.txt": "remove me\n", "rename.txt": "same content\n", "binary.dat": "old\x00data", "large.txt": "old\n"} {
		if e := os.WriteFile(filepath.Join(d, name), []byte(content), 0600); e != nil {
			t.Fatal(e)
		}
	}
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "base")
	base := gitTest(t, d, "rev-parse", "HEAD")
	if err := os.Remove(filepath.Join(d, "old.txt")); err != nil {
		t.Error(err)
	}
	if err := os.Rename(filepath.Join(d, "rename.txt"), filepath.Join(d, "renamed.txt")); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(d, "binary.dat"), []byte("new\x00data"), 0600); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(d, "pointer"), []byte("version https://git-lfs.github.com/spec/v1\noid sha256:abc\nsize 123\n"), 0600); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(d, ".gitattributes"), []byte("attr.bin binary\n"), 0600); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(d, "attr.bin"), []byte("looks like text\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "add", ".")
	gitTest(t, d, "update-index", "--add", "--cacheinfo", "160000,"+base+",external")
	gitTest(t, d, "commit", "-qm", "head")
	s, e := Prepare(context.Background(), PrepareOptions{Repository: d, Base: base, ExactBase: true})
	if e != nil {
		t.Fatal(e)
	}
	found := map[string]FileSnapshot{}
	for _, f := range s.Files {
		found[f.NewPath] = f
	}
	if !found["binary.dat"].IsBinary || !found["attr.bin"].IsBinary || !found["pointer"].IsLFS || !found["external"].IsSubmodule {
		t.Fatalf("classification missing: %+v", found)
	}
	if found["renamed.txt"].Operation != "R" || found["old.txt"].Head != nil {
		t.Fatal("rename or deletion lost")
	}
	doc, e := Analyze(s)
	if e != nil || s.IsComplete || doc.Coverage.IsComplete {
		t.Fatal("unavailable source was reported as complete")
	}
}
func TestPrepareUsesMergeBaseAndIgnoresAmbientRepository(t *testing.T) {
	d := t.TempDir()
	gitTest(t, d, "init", "-q")
	if err := os.WriteFile(filepath.Join(d, "a"), []byte("base\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "base")
	common := gitTest(t, d, "rev-parse", "HEAD")
	gitTest(t, d, "checkout", "-qb", "branch-a")
	if err := os.WriteFile(filepath.Join(d, "a"), []byte("a\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "commit", "-qam", "a")
	a := gitTest(t, d, "rev-parse", "HEAD")
	gitTest(t, d, "checkout", "-qb", "branch-b", common)
	if err := os.WriteFile(filepath.Join(d, "a"), []byte("b\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "commit", "-qam", "b")
	b := gitTest(t, d, "rev-parse", "HEAD")
	t.Setenv("GIT_DIR", filepath.Join(t.TempDir(), "missing"))
	s, e := Prepare(context.Background(), PrepareOptions{Repository: d, Base: a, Head: b})
	if e != nil {
		t.Fatal(e)
	}
	if s.BaseSha != common || s.StartSha != a || s.HeadSha != b {
		t.Fatalf("refs not pinned: %+v", s)
	}
}
func TestPrepareDoesNotRunExternalDiffOrTextconv(t *testing.T) {
	d := t.TempDir()
	gitTest(t, d, "init", "-q")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("base\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "base")
	base := gitTest(t, d, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("head\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "commit", "-qam", "head")
	sentinel := filepath.Join(d, "executed")
	script := filepath.Join(d, "dangerous-diff")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ntouch '"+sentinel+"'\nprintf altered\n"), 0700); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "config", "diff.external", script)
	gitTest(t, d, "config", "diff.test.textconv", script)
	if err := os.WriteFile(filepath.Join(d, ".git", "info", "attributes"), []byte("*.txt diff=test\n"), 0600); err != nil {
		t.Error(err)
	}
	s, e := Prepare(context.Background(), PrepareOptions{Repository: d, Base: base, ExactBase: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(sentinel); !os.IsNotExist(e) {
		t.Fatal("external command ran")
	}
	if len(s.Files) != 1 || s.Files[0].Head.Content != "head\n" {
		t.Fatal("source was transformed")
	}
}
func TestPrepareIgnoresDirtyAndPrivateAttributes(t *testing.T) {
	d := t.TempDir()
	gitTest(t, d, "init", "-q")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("base\n"), 0600); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(d, ".gitattributes"), []byte("*.txt diff\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "add", ".")
	gitTest(t, d, "commit", "-qm", "base")
	base := gitTest(t, d, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(d, "a.txt"), []byte("head\n"), 0600); err != nil {
		t.Error(err)
	}
	gitTest(t, d, "commit", "-qam", "head")
	clean, e := Prepare(context.Background(), PrepareOptions{Repository: d, Base: base, ExactBase: true})
	if e != nil {
		t.Fatal(e)
	}
	if err := os.WriteFile(filepath.Join(d, ".gitattributes"), []byte("*.txt -diff\n"), 0600); err != nil {
		t.Error(err)
	}
	if err := os.WriteFile(filepath.Join(d, ".git", "info", "attributes"), []byte("*.txt -diff\n"), 0600); err != nil {
		t.Error(err)
	}
	dirty, e := Prepare(context.Background(), PrepareOptions{Repository: d, Base: base, ExactBase: true})
	if e != nil {
		t.Fatal(e)
	}
	if clean.ManifestSha256 != dirty.ManifestSha256 {
		t.Fatal("dirty attributes changed the pinned review snapshot")
	}
}
