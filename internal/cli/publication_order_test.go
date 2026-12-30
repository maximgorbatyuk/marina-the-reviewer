package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

const (
	testModeFlag   = "--mode"
	testEventsFile = "review-events.jsonl"
	testEventsFlag = "--events-file"
)

func TestSavedPlanPublicationOrder(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	config, calls := staticLocalProvider(t)
	plan := savedStaticRegressionPlan(t, cwd, config)
	args := []string{"run", testInputFlag, plan, testConfigFlag, config, testRunDirFlag, filepath.Join(cwd, "run")}
	checkSavedPlanWriteFailures(t, args)

	archive, events := filepath.Join(cwd, testArchiveFile), filepath.Join(cwd, testEventsFile)
	result := checkSavedPlanReplay(t, append(args, testArchiveFlag, archive, testEventsFlag, events))
	report := readStaticCombinedTest(t, result)
	if report.Status != statusComplete || testValue(report.AIReason) != "review_completed" || calls.Load() != 1 {
		t.Fatalf("replay status=%q, reason=%q, requests=%d", report.Status, testValue(report.AIReason), calls.Load())
	}
	checkPublicationFile(t, archive, true)
	checkPublicationFile(t, events, true)
}

func checkSavedPlanWriteFailures(t *testing.T, args []string) {
	t.Helper()
	diagnostics := []string{
		"output could not be written",
		"execution archive could not be written",
		"events could not be written",
	}
	for failedWrite, wantDiagnostic := range diagnostics {
		t.Run(wantDiagnostic, func(t *testing.T) {
			dir := t.TempDir()
			paths := []string{
				filepath.Join(dir, testResultFile), filepath.Join(dir, testArchiveFile), filepath.Join(dir, testEventsFile),
			}
			if err := os.Mkdir(paths[failedWrite], 0700); err != nil {
				t.Fatal(err)
			}
			cmd := append(args, testOutputFlag, paths[0], testArchiveFlag, paths[1], testEventsFlag, paths[2])
			code, _, diagnostic := invokeStaticWorkflow(t, cmd...)
			if code != 5 || !strings.Contains(diagnostic, wantDiagnostic) {
				t.Fatalf("write failed with exit %d and diagnostic %q", code, diagnostic)
			}
			for i, path := range paths {
				if i != failedWrite {
					checkPublicationFile(t, path, i < failedWrite)
				}
			}
		})
	}
}

func checkSavedPlanReplay(t *testing.T, args []string) []byte {
	t.Helper()
	code, first, diagnostic := invokeStaticWorkflow(t, args...)
	if code != 0 {
		t.Fatalf("replay failed with exit %d: %s", code, diagnostic)
	}
	code, second, diagnostic := invokeStaticWorkflow(t, args...)
	if code != 0 || !bytes.Equal(first, second) {
		t.Fatalf("repeated replay changed the result: exit %d: %s", code, diagnostic)
	}
	return second
}

func TestBundlePublicationOrder(t *testing.T) {
	for _, mode := range []engine.ReviewMode{engine.ModeStatic, engine.ModeAll} {
		t.Run(string(mode), func(t *testing.T) {
			cwd := t.TempDir()
			config, calls := staticLocalProvider(t)
			args, dir := staticBundleArguments(t, cwd)
			args = append(args, testModeFlag, string(mode), testConfigFlag, config)
			checkBundleOutputReplay(t, cwd, args)
			wantCalls := int32(0)
			if mode == engine.ModeAll {
				wantCalls = 1
			}
			if calls.Load() != wantCalls {
				t.Fatalf("bundle calls=%d, want %d", calls.Load(), wantCalls)
			}
			checkPublicationFile(t, filepath.Join(dir, "bundle.json"), true)
		})
	}
}

func checkBundleOutputReplay(t *testing.T, cwd string, args []string) {
	t.Helper()
	blocked := t.TempDir()
	archive := filepath.Join(cwd, testArchiveFile)
	assertBundlePublicationFailure(t, cwd, args, blocked, archive)
	checkPublicationFile(t, archive, false)
	result := filepath.Join(cwd, testResultFile)
	assertBundlePublicationFailure(t, cwd, args, result, blocked)
	before := readPublicationFile(t, result)
	args = append(args, testOutputFlag, result, testArchiveFlag, archive)
	first := invokeStaticBundle(t, cwd, 0, args...)
	archiveBefore := readPublicationFile(t, archive)
	second := invokeStaticBundle(t, cwd, 0, args...)
	if !bytes.Equal(before, readPublicationFile(t, result)) ||
		!bytes.Equal(archiveBefore, readPublicationFile(t, archive)) {
		t.Fatal("replaying a completed bundle changed its result reference or archive")
	}
	if first.Status != statusComplete || second.Status != first.Status {
		t.Fatalf("replayed bundle status changed: %q, %q", first.Status, second.Status)
	}
	firstHash, secondHash := first.Entries[engine.EntryArchive].Sha256, second.Entries[engine.EntryArchive].Sha256
	if firstHash == "" || secondHash != firstHash {
		t.Fatalf("replayed bundle archive hash: first %q, second %q", firstHash, secondHash)
	}
}

func assertBundlePublicationFailure(t *testing.T, cwd string, args []string, result, archive string) {
	t.Helper()
	cmd := append(args, testOutputFlag, result, testArchiveFlag, archive)
	code, stdout, diagnostic := runStaticTestCLI(t, cwd, cmd...)
	if code != 5 || len(stdout) != 0 || !strings.Contains(diagnostic, "output must be a regular file") {
		t.Fatalf("write failure: exit %d, stdout %q, diagnostic %q", code, stdout, diagnostic)
	}
}

func TestArchiveBundlePublicationOrder(t *testing.T) {
	cwd := t.TempDir()
	args, dir := staticBundleArguments(t, cwd)
	invokeStaticBundle(t, cwd, 0, append(args, testModeFlag, string(engine.ModeStatic))...)
	args = []string{commandArchive, "--artifacts-dir", dir}
	blocked := t.TempDir()
	export := filepath.Join(cwd, "public")
	code, out, diagnostic := runStaticTestCLI(t, cwd, append(args, testOutputFlag, blocked, "--export-dir", export)...)
	if code != 5 || len(out) != 0 || !strings.Contains(diagnostic, `"phase":"archive"`) {
		t.Fatalf("archive write failure: exit %d, output %q, diagnostic %q", code, out, diagnostic)
	}
	checkPublicationFile(t, export, false)
	assertExporterSaved(t, dir)
	archive := filepath.Join(cwd, testArchiveFile)
	code, out, diagnostic = runStaticTestCLI(t, cwd, append(args, testOutputFlag, archive, "--export-dir", blocked)...)
	if code != 5 || len(out) != 0 || !strings.Contains(diagnostic, `"phase":"export"`) {
		t.Fatalf("export failure: exit %d, output %q, diagnostic %q", code, out, diagnostic)
	}
	checkPublicationFile(t, archive, true)
}

func assertExporterSaved(t *testing.T, dir string) {
	t.Helper()
	saved, err := engine.OpenBundle(dir, "")
	if err != nil || saved.Manifest.Exporter == nil {
		t.Fatalf("exporter was not saved before publishing: %v", err)
	}
}

func TestArchiveBundleHoldsLeaseThroughOutput(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	args, dir := staticBundleArguments(t, cwd)
	manifest := invokeStaticBundle(t, cwd, 0, append(args, testModeFlag, string(engine.ModeStatic))...)
	for _, tc := range []struct {
		name, diagnostic string
		code             int
		failOutput       bool
	}{
		{"canceled during output", "review canceled", 130, false},
		{"output error", "output could not be written: test output failure", 5, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			out := &archiveLeaseWriter{
				directory: dir, identity: manifest.InvocationSha256, cancel: cancel, failOutput: tc.failOutput,
			}
			var diag bytes.Buffer
			code := RunContext(ctx, []string{commandArchive, "--artifacts-dir", dir}, bytes.NewReader(nil), out, &diag)
			if code != tc.code || !strings.Contains(diag.String(), tc.diagnostic) {
				t.Fatalf("archive exit %d, diagnostic %q", code, diag.String())
			}
			if out.lockErr == nil || !strings.Contains(out.lockErr.Error(), "locked by another writer") {
				t.Fatalf("lease during archive output: %v", out.lockErr)
			}
			lease, err := runstore.Open(dir, manifest.InvocationSha256)
			if err != nil {
				t.Fatalf("lease after archive output: %v", err)
			}
			lease.Close()
		})
	}
}

type archiveLeaseWriter struct {
	directory, identity string
	cancel              context.CancelFunc
	lockErr             error
	failOutput          bool
}

func (w *archiveLeaseWriter) Write(data []byte) (int, error) {
	lease, err := runstore.Open(w.directory, w.identity)
	w.lockErr = err
	if err == nil {
		lease.Close()
	}
	w.cancel()
	if w.failOutput {
		return 0, errors.New("test output failure")
	}
	return len(data), nil
}

func checkPublicationFile(t *testing.T, path string, wantFile bool) {
	t.Helper()
	info, err := os.Stat(path)
	if wantFile {
		if err != nil || !info.Mode().IsRegular() {
			t.Fatalf("missing publication file %s: %v", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no publication at %s: %v", path, err)
	}
}

func readPublicationFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
