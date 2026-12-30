package review

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestStaticContextUsesPinnedObjects(t *testing.T) {
	dir, snapshot := staticContextFixture(t, map[string]string{
		"project Library.csproj": "<Project/>\n",
		"Existing\tpart.CS":      "partial class Existing {}\n",
		"shared.ts":              "export const name = 'original';\n",
		"unrelated.py":           "print('unsupported')\n",
		"binary.ts":              "a\x00b",
		"pointer.rs":             "version https://git-lfs.github.com/spec/v1\noid sha256:unused\nsize 12\n",
	}, func(dir string) error {
		return os.Symlink("shared.ts", filepath.Join(dir, "symbolic.ts"))
	})
	writeStaticContextFixture(t, dir, "shared.ts", "dirty working tree\n")
	writeStaticContextFixture(t, dir, "untracked.rs", "struct Untracked;\n")
	status := gitTest(t, dir, "status", "--porcelain=v1", "-z")
	original, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	selected, err := PrepareStaticContext(t.Context(), snapshot, []string{".ts", ".CS", ".rs"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := selected.Validate(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	if len(selected.Sources) != 4 || len(selected.Missing) != 6 || len(selected.ProjectMarkers) != 2 {
		t.Fatalf("unexpected context size: %d sources, %d gaps, %d projects", len(selected.Sources), len(selected.Missing), len(selected.ProjectMarkers))
	}
	for i, source := range selected.Sources {
		wantPath, wantSource := "Existing\tpart.CS", "partial class Existing {}\n"
		if i%2 == 1 {
			wantPath, wantSource = "shared.ts", "export const name = 'original';\n"
		}
		if source.Path != wantPath || source.Content != wantSource || source.Revision != Revision(i/2) {
			t.Errorf("unexpected pinned source: %+v", source)
		}
	}
	for i, marker := range selected.ProjectMarkers {
		if marker.Path != "project Library.csproj" || marker.Revision != Revision(i) {
			t.Errorf("unexpected project marker: %+v", marker)
		}
	}
	wantGaps := []string{"static_context_binary", "static_context_lfs", "static_context_symlink"}
	for i, gap := range selected.Missing {
		if gap.Reason != wantGaps[i%len(wantGaps)] || gap.Revision != Revision(i/len(wantGaps)) {
			t.Errorf("unexpected context gap: %+v", gap)
		}
	}
	if got := gitTest(t, dir, "status", "--porcelain=v1", "-z"); got != status {
		t.Fatalf("context preparation changed reviewed working tree: %q -> %q", status, got)
	}
	current, err := json.Marshal(snapshot)
	if err != nil || string(original) != string(current) {
		t.Fatalf("original snapshot changed: %v", err)
	}
	t.Setenv("GIT_OBJECT_DIRECTORY", filepath.Join(dir, "ignored-objects"))
	repeat, err := PrepareStaticContext(t.Context(), snapshot, []string{".rs", ".cs", ".ts", ".ts", ".csproj"}, nil)
	if err != nil || !reflect.DeepEqual(selected, repeat) {
		t.Fatalf("context identity changed with suffix order or Git environment: %v", err)
	}
	changed := selected
	changed.Sources = append([]SourceSnapshot(nil), selected.Sources...)
	changed.Sources[0].Content = "changed"
	if err := changed.Validate(t.Context(), snapshot); err == nil {
		t.Fatal("tampered context content accepted")
	}
	changed = selected
	changed.ProjectMarkers = changed.ProjectMarkers[:1]
	if err := changed.Validate(t.Context(), snapshot); err == nil {
		t.Fatal("tampered context markers accepted")
	}
	other := snapshot
	other.ManifestSha256 = strings.Repeat("f", 64)
	if err := selected.Validate(t.Context(), other); err == nil {
		t.Fatal("context accepted for a different manifest")
	}
	record := selected.Record()
	identity := Snapshot{BaseSha: snapshot.BaseSha, StartSha: snapshot.StartSha, HeadSha: snapshot.HeadSha, ManifestSha256: snapshot.ManifestSha256}
	if err := record.Validate(t.Context(), identity); err != nil {
		t.Fatal(err)
	}
	recordJSON, err := json.Marshal(record)
	if err != nil || strings.Contains(string(recordJSON), `"content"`) || strings.Contains(string(recordJSON), "partial class Existing") {
		t.Fatalf("persistent context must contain identities only: %v", err)
	}
	if err := json.Unmarshal(recordJSON, &record); err != nil {
		t.Fatal(err)
	}
	if err := record.Validate(t.Context(), identity); err != nil {
		t.Fatalf("stored identities were changed by JSON: %v", err)
	}
	record.Sources[0].Sha256 = strings.Repeat("f", 64)
	if err := record.Validate(t.Context(), identity); err == nil {
		t.Fatal("tampered stored source digest accepted")
	}
}

func TestStaticContextReportsBudgetAndUnavailableGit(t *testing.T) {
	_, snapshot := staticContextFixture(t, map[string]string{
		"large.cs": strings.Repeat("x", (4<<20)+1),
		"a.cs":     strings.Repeat("a", (2<<20)+1),
		"b.cs":     strings.Repeat("b", (2<<20)+1),
	}, nil)
	selected, err := PrepareStaticContext(t.Context(), snapshot, []string{".cs"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(selected.Sources) != 2 || selected.Sources[0].Path != "a.cs" || selected.Sources[1].Path != "a.cs" {
		t.Fatalf("budget should keep an unchanged source for both revisions, got %d sources", len(selected.Sources))
	}
	seen := map[string]int{}
	for _, gap := range selected.Missing {
		seen[gap.Reason]++
	}
	if seen["static_context_budget"] != 2 || seen["static_context_source_limit"] != 2 {
		t.Fatalf("budget restrictions missing: %+v", selected.Missing)
	}
	if err := selected.Validate(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := PrepareStaticContext(ctx, snapshot, []string{".cs"}, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled preparation: %v", err)
	}
	snapshot.Repository = filepath.Join(t.TempDir(), "missing")
	selected, err = PrepareStaticContext(t.Context(), snapshot, []string{".cs"}, nil)
	if err != nil || len(selected.Sources) != 0 || len(selected.Missing) != 2 {
		t.Fatalf("missing Git checkout: %+v, %v", selected, err)
	}
	for _, gap := range selected.Missing {
		if gap.Path != "" || gap.Reason != "static_context_unavailable" {
			t.Errorf("unexpected missing checkout gap: %+v", gap)
		}
	}
}

func staticContextFixture(t *testing.T, files map[string]string, extra func(string) error) (string, Snapshot) {
	t.Helper()
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	dir := t.TempDir()
	gitTest(t, dir, "init", "-q")
	for name, content := range files {
		writeStaticContextFixture(t, dir, name, content)
	}
	if extra != nil {
		if err := extra(dir); err != nil {
			t.Fatal(err)
		}
	}
	writeStaticContextFixture(t, dir, "Changed.cs", "class Before {}\n")
	gitTest(t, dir, "add", ".")
	gitTest(t, dir, "-c", "core.hooksPath=/dev/null", "commit", "-qm", "base")
	base := gitTest(t, dir, "rev-parse", "HEAD")
	writeStaticContextFixture(t, dir, "Changed.cs", "class After {}\n")
	gitTest(t, dir, "-c", "core.hooksPath=/dev/null", "commit", "-qam", "head")
	snapshot, err := Prepare(t.Context(), PrepareOptions{Repository: dir, Base: base, Head: "HEAD", ExactBase: true})
	if err != nil {
		t.Fatal(err)
	}
	return dir, snapshot
}

func writeStaticContextFixture(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
