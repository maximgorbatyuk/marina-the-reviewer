package cli

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

func TestBundlePublicExportExcludesUncommittedSource(t *testing.T) {
	for _, mode := range []string{"static", "all"} {
		t.Run(mode, func(t *testing.T) {
			cwd := t.TempDir()
			failed, dir := staticBundleArguments(t, cwd)
			code, _, diagnostic := runStaticTestCLI(t, cwd, append(failed, "--mode", "static", "--max-bundle-parts", "1")...)
			if code != 5 || !strings.Contains(diagnostic, "REVIEW_BUNDLE_RESOURCE_LIMIT") {
				t.Fatalf("interrupted invocation: %d %s", code, diagnostic)
			}
			oldParts, err := os.ReadDir(filepath.Join(dir, "content"))
			if err != nil || len(oldParts) != 1 {
				t.Fatalf("expected one orphaned snapshot part, got %d: %v", len(oldParts), err)
			}
			if _, err := os.Stat(filepath.Join(dir, "bundle.json")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("failed invocation committed a manifest: %v", err)
			}

			repo := staticTestRepository(t, map[string]string{"other.go": "package other\nconst otherInvocation = 3\n"})
			cmd := exec.CommandContext(t.Context(), "git", "-C", repo, "rev-parse", "HEAD^", "HEAD")
			pins, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			revisions := strings.Fields(string(pins))
			args := []string{"review", "--repo", repo, "--base-sha", revisions[0], "--start-sha", revisions[0], "--head-sha", revisions[1], "--artifacts-dir", dir, "--mode", mode}
			var calls atomic.Int32
			want := 0
			if mode == "all" {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					calls.Add(1)
					http.Error(w, "synthetic provider rejection", http.StatusUnauthorized)
				}))
				t.Cleanup(server.Close)
				t.Setenv("MTR_EXPORT_TEST_TOKEN", "test-token")
				config := filepath.Join(cwd, "provider.json")
				text := `{"version":1,"routing":{"primary":"local"},"profiles":{"local":{"baseUrl":"` + server.URL + `","model":"fixture","apiKeyEnv":"MTR_EXPORT_TEST_TOKEN","contextLength":65536}}}`
				if err := os.WriteFile(config, []byte(text), 0600); err != nil {
					t.Fatal(err)
				}
				args = append(args, "--config", config)
				want = 4
			}
			first := invokeStaticBundle(t, cwd, want, args...)
			exportDir := filepath.Join(cwd, "public")
			archive := filepath.Join(cwd, "archive.json")
			invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", dir, "--export-dir", exportDir, "--output", archive)
			reopened := invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", exportDir)
			if reopened.Entries["static"].Sha256 != first.Entries["static"].Sha256 {
				t.Fatal("export changed the published static result")
			}
			if mode == "all" {
				var saved struct {
					Attempts []struct {
						Diagnostic struct {
							RawResponseRef runstore.ContentRef
						}
					}
				}
				data, err := os.ReadFile(archive)
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(data, &saved); err != nil || len(saved.Attempts) != 1 || saved.Attempts[0].Diagnostic.RawResponseRef.ByteLength == 0 || calls.Load() != 1 {
					t.Fatalf("export did not retain exactly one provider diagnostic: %v", err)
				}
			}
			if _, err := os.Stat(filepath.Join(exportDir, "content", oldParts[0].Name())); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("export included a source part from a failed invocation: %v", err)
			}
		})
	}
}
