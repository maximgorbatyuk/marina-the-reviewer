package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
)

func TestBundleCompletedReplayAfterDeadline(t *testing.T) {
	cwd := t.TempDir()
	config, calls := staticLocalProvider(t)
	args, dir := staticBundleArguments(t, cwd)
	args = append(args, "--config", config)
	first := invokeStaticBundle(t, cwd, 0, args...)
	expire := func(directory string) {
		t.Helper()
		bundle, err := engine.OpenBundle(directory, "")
		if err != nil {
			t.Fatal(err)
		}
		bundle.Manifest.StartedAt = time.Now().Add(-2 * time.Hour).UTC()
		if err := bundle.SaveManifest(); err != nil {
			t.Fatal(err)
		}
	}
	expire(dir)
	output := filepath.Join(cwd, "restored.json")
	replay := invokeStaticBundle(t, cwd, 0, append(args, "--output", output)...)
	if calls.Load() != 1 || replay.PlanHash != first.PlanHash || replay.Entries["static"].Sha256 != first.Entries["static"].Sha256 {
		t.Fatal("completed replay changed identity or repeated inference")
	}
	if _, err := os.Stat(output); err != nil {
		t.Fatal(err)
	}

	incompleteCWD := t.TempDir()
	incomplete, incompleteDir := staticBundleArguments(t, incompleteCWD)
	missing := filepath.Join(incompleteCWD, "later.json")
	incomplete = append(incomplete, "--config", missing)
	unstarted := invokeStaticBundle(t, incompleteCWD, 5, incomplete...)
	if unstarted.FinishedAt != nil || unstarted.Entries["plan"].Sha256 != "" || unstarted.Entries["static"].Sha256 == "" {
		t.Fatal("test did not stop before planning")
	}
	expire(incompleteDir)
	ready, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(missing, ready, 0600); err != nil {
		t.Fatal(err)
	}
	invokeStaticBundle(t, incompleteCWD, 124, incomplete...)
	if calls.Load() != 1 {
		t.Fatal("expired unfinished invocation made a request")
	}
	incompleteBundle, err := engine.OpenBundle(incompleteDir, "")
	if err != nil {
		t.Fatal(err)
	}
	finishedAt := time.Now().UTC()
	incompleteBundle.Manifest.FinishedAt = &finishedAt
	if err := incompleteBundle.SaveManifest(); err != nil {
		t.Fatal(err)
	}
	corrupt := invokeStaticBundle(t, incompleteCWD, 5, incomplete...)
	if calls.Load() != 1 || corrupt.Entries["plan"].Sha256 != "" {
		t.Fatal("corrupt completed invocation reached planning or inference")
	}
}
func TestBundleRepositoryAliasReopens(t *testing.T) {
	cwd := t.TempDir()
	args, _ := staticBundleArguments(t, cwd)
	repo := args[2]
	nested := filepath.Join(t.TempDir(), "subdir")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(filepath.Dir(repo), "alias")
	if err := os.Symlink(nested, alias); err != nil {
		t.Fatal(err)
	}
	args[2] = alias + "/../" + filepath.Base(repo)
	args = append(args, "--mode", "static")
	first := invokeStaticBundle(t, cwd, 0, args...)
	second := invokeStaticBundle(t, cwd, 0, args...)
	if first.InvocationSha256 != second.InvocationSha256 {
		t.Fatalf("resume bound to another source, %s vs %s", first.InvocationSha256, second.InvocationSha256)
	}
}

func TestReviewAndBundleArchiveCasefoldDestination(t *testing.T) {
	for _, bundle := range []bool{false, true} {
		name := "review"
		if bundle {
			name = "bundle"
		}
		t.Run(name, func(t *testing.T) {
			cwd := t.TempDir()
			probe := filepath.Join(cwd, "probe")
			if err := os.WriteFile(probe, []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(filepath.Join(cwd, "PROBE"))
			caseSensitive := errors.Is(err, os.ErrNotExist)
			if err != nil && !caseSensitive {
				t.Fatal(err)
			}
			config, calls := staticLocalProvider(t)
			args, dir := staticBundleArguments(t, cwd)
			if !bundle {
				dir = filepath.Join(cwd, "run")
				args = append(args[:len(args)-2], "--run-dir", dir)
			}
			output := filepath.Join(cwd, "nested", "metrics.json")
			archive := filepath.Join(cwd, "NESTED", "METRICS.JSON")
			args = append(args, "--config", config, "--output", output, "--archive-output", archive)
			code, _, diagnostic := runStaticTestCLI(t, cwd, args...)
			if caseSensitive {
				if code != 0 || calls.Load() != 1 {
					t.Fatalf("separate destinations: exit=%d calls=%d: %s", code, calls.Load(), diagnostic)
				}
				for _, path := range []string{output, archive} {
					if _, err := os.Stat(path); err != nil {
						t.Fatal(err)
					}
				}
				return
			}
			if code == 0 || calls.Load() != 0 {
				t.Fatalf("conflicting destinations: exit=%d calls=%d: %s", code, calls.Load(), diagnostic)
			}
			if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("conflict was checked after creating the run: %v", err)
			}
		})
	}
}

func TestBundleManifestCancellationRetainsResult(t *testing.T) {
	for _, variant := range []string{"static", "stopped", "combined"} {
		t.Run(variant, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)
			args, dir := staticBundleArguments(t, cwd)
			switch variant {
			case "static":
				args = append(args, "--mode", "static")
			case "stopped":
				args = append(args, "--stop-before-ai-on", "warning")
				writeStaticTestConfig(t, cwd, "max_line_length = 7\nseverity.max_line_length = \"warning\"\n")
			case "combined":
				config, _ := staticLocalProvider(t)
				args = append(args, "--config", config)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			output := &bundleCancelWriter{cancel: cancel}
			var diag bytes.Buffer
			code := RunContext(ctx, args, bytes.NewReader(nil), output, &diag)
			var manifest engine.ArtifactBundle
			if err := json.Unmarshal(output.Bytes(), &manifest); err != nil || manifest.Entries["static"].Sha256 == "" {
				t.Fatalf("lost static manifest while publishing it: %v", err)
			}
			if saved, err := engine.OpenBundle(dir, ""); err != nil || saved.Manifest.FinishedAt == nil {
				t.Fatalf("retained result is missing: %v", err)
			}
			if code != 130 || !strings.Contains(diag.String(), "canceled") {
				t.Fatalf("canceled manifest indicated exit %d, diag=%s", code, diag.String())
			}
		})
	}
}

type bundleCancelWriter struct {
	bytes.Buffer
	cancel context.CancelFunc
}

func (w *bundleCancelWriter) Write(data []byte) (int, error) {
	w.cancel()
	return w.Buffer.Write(data)
}

func TestBundleRejectsDirectoryAsOutput(t *testing.T) {
	cwd := t.TempDir()
	config, calls := staticLocalProvider(t)
	args, dir := staticBundleArguments(t, cwd)
	code, _, diagnostic := runStaticTestCLI(t, cwd, append(args, "--config", config, "--output", dir)...)
	if calls.Load() != 0 || !strings.Contains(diagnostic, "protected") {
		t.Fatalf("artifact directory used as file output: exit=%d HTTP=%d: %s", code, calls.Load(), diagnostic)
	}
}
