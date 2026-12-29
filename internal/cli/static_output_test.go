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
	for _, name := range []string{"existing", "missing", "symlink", "symlink traversal"} {
		t.Run(name, func(t *testing.T) {
			cwd := t.TempDir()
			config := filepath.Join(cwd, ".marinadoreview", "config.toml")
			output := filepath.Join(".marinadoreview", "CONFIG.TOML")
			if name == "missing" {
				output = filepath.Join(".MARINADOREVIEW", "CONFIG.TOML")
			} else {
				writeStaticTestConfig(t, cwd, original)
			}
			if name == "symlink" {
				alias := filepath.Join(t.TempDir(), "settings-alias")
				if err := os.Symlink(filepath.Dir(config), alias); err != nil {
					t.Fatal(err)
				}
				output = filepath.Join(alias, "CONFIG.TOML")
			}
			if name == "symlink traversal" {
				nested := filepath.Join(filepath.Dir(config), "nested")
				if err := os.Mkdir(nested, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(nested, filepath.Join(cwd, "alias")); err != nil {
					t.Fatal(err)
				}
				output = "alias/../config.toml"
			}
			code, stdout, stderr := run(t, cwd, output)
			if code != 2 || len(stdout) != 0 || !strings.Contains(stderr, "conflicts with .marinadoreview/config.toml") {
				t.Errorf("output %q: exit %d, stdout %q, stderr %q", output, code, stdout, stderr)
			}
			if name == "missing" {
				for _, dir := range []string{".marinadoreview", ".MARINADOREVIEW"} {
					if _, err := os.Stat(filepath.Join(cwd, dir)); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("unexpected configuration directory %q: %v", dir, err)
					}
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
		if code != 0 || len(stdout) != 0 || stderr != "" {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		data, err := os.ReadFile(output)
		if err != nil {
			t.Fatal(err)
		}
		decodeStaticTestResult(t, data)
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
		if code != 0 || len(stdout) != 0 || stderr != "" {
			t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		data, err := os.ReadFile(filepath.Join(other, "config.toml"))
		if err != nil {
			t.Fatal(err)
		}
		decodeStaticTestResult(t, data)
		assertStaticConfigContents(t, config, original)
	})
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
