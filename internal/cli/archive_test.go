package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

const (
	testReviewCommand = "review"
	testArchiveFile   = "archive.json"
	testResultFile    = "result.json"
	testOutputFlag    = "--output"
	testArchiveFlag   = "--archive-output"
	testRunDirFlag    = "--run-dir"
	testConfigFlag    = "--config"
)

var protectedRunFiles = []string{"plan.json", "state.json", "events.jsonl", "writer.lock"}

func TestArchiveCapabilityIsExplicit(t *testing.T) {
	var output, diagnostic bytes.Buffer
	if code := Run([]string{"capabilities", "--json"}, &bytes.Buffer{}, &output, &diagnostic); code != 0 {
		t.Fatalf("capabilities: %d %s", code, diagnostic.String())
	}
	var capability struct {
		ExecutionArchiveVersion int `json:"executionArchiveVersion"`
	}
	if err := json.Unmarshal(output.Bytes(), &capability); err != nil || capability.ExecutionArchiveVersion != 1 {
		t.Fatal("execution archive capability is missing")
	}
}

func TestArchiveOutputCannotAliasProtectedPaths(t *testing.T) {
	root := t.TempDir()
	directory := filepath.Join(root, "run")
	nested := filepath.Join(directory, "nested")
	if err := os.MkdirAll(nested, 0700); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(nested, alias); err != nil {
		t.Fatal(err)
	}
	extraFiles := []string{"input.json", testResultFile, "events-export.json"}
	for _, name := range append(extraFiles, protectedRunFiles...) {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(directory, name)
			if err := os.WriteFile(path, []byte("retained"), 0600); err != nil {
				t.Fatal(err)
			}
			output := alias + string(os.PathSeparator) + ".." + string(os.PathSeparator) + name
			for _, command := range []string{commandArchive, "run", testReviewCommand} {
				if command == commandArchive && name == testResultFile {
					continue
				}
				a := arguments{ioArguments: ioArguments{
					runDir: directory, archiveOutput: output,
					input:      filepath.Join(directory, "input.json"),
					eventsFile: filepath.Join(directory, "events-export.json"),
					output:     filepath.Join(directory, testResultFile),
				}}
				if command == commandArchive {
					a.output, a.archiveOutput = output, ""
				}
				if err := validateReviewOutputPaths(command, a); err == nil {
					t.Errorf("%s accepted an alias of a protected path", command)
				}
			}
		})
	}
}

func TestArchiveOutputAllowsNewDirectoriesThroughAlias(t *testing.T) {
	root := t.TempDir()
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	a := arguments{ioArguments: ioArguments{
		runDir:        filepath.Join(root, "new-run"),
		archiveOutput: filepath.Join(alias, "new", "nested", testArchiveFile),
		output:        "-",
	}}
	if err := validateArchivePaths("run", a); err != nil {
		t.Fatalf("separate new output was rejected: %v", err)
	}
}

func TestArchiveOutputCannotReplaceRunState(t *testing.T) {
	directory := t.TempDir()
	for _, name := range protectedRunFiles {
		var output, diagnostic bytes.Buffer
		args := []string{commandArchive, testRunDirFlag, directory, testOutputFlag, filepath.Join(directory, name)}
		code := Run(args, &bytes.Buffer{}, &output, &diagnostic)
		if code != 2 || output.Len() != 0 {
			t.Fatalf("unsafe archive output %s: %d %s", name, code, diagnostic.String())
		}
	}
}

func TestCombinedArchiveStatus(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cfg, calls := staticLocalProvider(t)
	repo := staticTestRepository(t, map[string]string{
		"good.go":   "package fixture\nfunc worked() {}\n",
		"broken.ts": "function (\n",
	})
	run := filepath.Join(cwd, "run")
	archive := filepath.Join(cwd, testArchiveFile)
	code, out, diagnostic := invokeStaticWorkflow(t, testReviewCommand, "--repo", repo,
		"--base", "HEAD^", testConfigFlag, cfg,
		testRunDirFlag, run, testArchiveFlag, archive)
	result := readStaticCombinedTest(t, out)
	if code != 3 || calls.Load() == 0 ||
		result.Status != statusPartial || result.Static.Status != string(staticanalysis.Partial) {
		t.Fatalf("exit %d, requests %d, result %+v, diagnostic %q", code, calls.Load(), result, diagnostic)
	}
	assertCombinedArchiveStatus(t, readPublicationFile(t, archive))
	code, out, diagnostic = invokeStaticWorkflow(t, commandArchive, testRunDirFlag, run)
	if code != 0 {
		t.Fatalf("archive exit %d: %s", code, diagnostic)
	}
	assertCombinedArchiveStatus(t, out)
}

func assertCombinedArchiveStatus(t *testing.T, raw []byte) {
	t.Helper()
	var archive struct{ Status, ReviewStatus string }
	if err := json.Unmarshal(raw, &archive); err != nil ||
		archive.Status != statusComplete || archive.ReviewStatus != statusPartial {
		t.Errorf("archive status %q, review status %q, decode %v", archive.Status, archive.ReviewStatus, err)
	}
}
