package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStaticOutputProtectsConfig(t *testing.T) {
	repo := staticTestRepository(t, map[string]string{"example.go": "package example\n"})
	const original = "max_line_length = 90\n"
	run := func(t *testing.T, cwd, output string) (int, []byte, string) {
		t.Helper()
		return runStaticTestCLI(t, cwd, "review", "--mode", "static", "--repo", repo, "--base", "HEAD^", "--output", output)
	}
	cases := []struct {
		name, pathKind string
		mixedCase      bool
	}{
		{"existing", "existing", false},
		{"missing", "missing", false},
		{"symlink", "symlink", false},
		{"symlink traversal", "symlink traversal", false},
		{"existing mixed case", "existing", true},
		{"missing mixed case", "missing", true},
		{"symlink mixed case", "symlink", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			config := filepath.Join(cwd, ".marinadoreview", "config.toml")
			if tc.pathKind != "missing" {
				writeStaticTestConfig(t, cwd, original)
			}
			output := staticConfigTestOutput(t, cwd, tc.pathKind, tc.mixedCase)
			conflict := !tc.mixedCase || staticConfigTestIgnoresCase(t, cwd)
			code, stdout, stderr := run(t, cwd, output)
			if conflict {
				if code != 2 || len(stdout) != 0 || !strings.Contains(stderr, "conflicts with .marinadoreview/config.toml") {
					t.Errorf("conflicting output %q: exit %d, stdout %q, stderr %q", output, code, stdout, stderr)
				}
			} else {
				assertStaticConfigTestReport(t, output, code, stdout, stderr)
			}
			if tc.pathKind == "missing" {
				if _, err := os.Stat(filepath.Dir(config)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("unexpected configuration directory: %v", err)
				}
				return
			}
			assertStaticConfigContents(t, config, original)
		})
	}

	t.Run("separate output", func(t *testing.T) {
		cwd := t.TempDir()
		config := writeStaticTestConfig(t, cwd, original)
		output := filepath.Join(t.TempDir(), ".marinadoreview", "config.toml")
		code, stdout, stderr := run(t, cwd, output)
		assertStaticConfigTestReport(t, output, code, stdout, stderr)
		assertStaticConfigContents(t, config, original)
	})

	t.Run("separate symlink traversal", func(t *testing.T) {
		cwd := t.TempDir()
		config := writeStaticTestConfig(t, cwd, original)
		other := t.TempDir()
		nested := filepath.Join(other, "nested")
		if err := os.Mkdir(nested, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(nested, filepath.Join(cwd, "alias")); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := run(t, cwd, "alias/../config.toml")
		assertStaticConfigTestReport(t, filepath.Join(other, "config.toml"), code, stdout, stderr)
		assertStaticConfigContents(t, config, original)
	})
}

func staticConfigTestOutput(t *testing.T, cwd, kind string, mixedCase bool) string {
	t.Helper()
	const configDir = ".marinadoreview"
	name := "config.toml"
	if mixedCase {
		name = strings.ToUpper(name)
	}
	switch kind {
	case "missing":
		if mixedCase {
			return filepath.Join(cwd, strings.ToUpper(configDir), name)
		}
	case "symlink":
		alias := filepath.Join(t.TempDir(), "settings-alias")
		if err := os.Symlink(filepath.Join(cwd, configDir), alias); err != nil {
			t.Fatal(err)
		}
		return filepath.Join(alias, name)
	case "symlink traversal":
		nested := filepath.Join(cwd, configDir, "nested")
		if err := os.Mkdir(nested, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(nested, filepath.Join(cwd, "alias")); err != nil {
			t.Fatal(err)
		}
		return "alias/../config.toml"
	}
	return filepath.Join(cwd, configDir, name)
}

func staticConfigTestIgnoresCase(t *testing.T, cwd string) bool {
	t.Helper()
	if err := os.WriteFile(filepath.Join(cwd, "case-probe"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(cwd, "CASE-PROBE"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

func assertStaticConfigTestReport(t *testing.T, output string, code int, stdout []byte, stderr string) {
	t.Helper()
	if code != 0 || len(stdout) != 0 || stderr != "" {
		t.Fatalf("separate output %q: exit %d, stdout %q, stderr %q", output, code, stdout, stderr)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	decodeStaticTestResult(t, data)
}

func assertStaticConfigContents(t *testing.T, config, want string) {
	t.Helper()
	data, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != want {
		t.Fatal("static review changed the existing configuration")
	}
}
