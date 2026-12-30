package staticanalysis

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestStaticConfigTOML(t *testing.T) {
	t.Run("missing", func(t *testing.T) {
		cwd := t.TempDir()
		policy, err := LoadPolicy(cwd)
		if err != nil || !reflect.DeepEqual(policy, DefaultPolicy()) {
			t.Fatalf("missing directory: policy=%+v err=%v", policy, err)
		}
		directory := filepath.Join(cwd, ".marinadoreview")
		if _, err := os.Lstat(directory); !os.IsNotExist(err) {
			t.Fatal("loading defaults created a configuration directory")
		}
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		policy, err = LoadPolicy(cwd)
		if err != nil || !reflect.DeepEqual(policy, DefaultPolicy()) {
			t.Fatalf("missing file: policy=%+v err=%v", policy, err)
		}
	})
	t.Run("empty", func(t *testing.T) {
		if policy := loadTestPolicy(t, ""); !reflect.DeepEqual(policy, DefaultPolicy()) {
			t.Fatalf("empty configuration = %+v, want defaults", policy)
		}
	})
	t.Run("fields", func(t *testing.T) {
		policy := loadTestPolicy(t, `max_line_length = 90
severity.max_line_length = "error"

[languages.typescript]
max_line_length = 72
enabled.max_line_length = false
`)
		if settings := policy.Rule(TypeScript, MaxLineLength); settings != (RuleSettings{Enabled: false, Severity: Error, Threshold: 72}) {
			t.Fatalf("TypeScript settings = %+v", settings)
		}
		if settings := policy.Rule(CSharp, MaxLineLength); settings != (RuleSettings{Enabled: true, Severity: Error, Threshold: 90}) {
			t.Fatalf("C# settings = %+v", settings)
		}
	})
	t.Run("inline tables", func(t *testing.T) {
		policy := loadTestPolicy(t, `enabled = { trailing_whitespace = false }
languages = { go = { enabled = { trailing_whitespace = true }, max_line_length = 0 } }
`)
		if !policy.Rule(Go, TrailingWhitespace).Enabled || policy.Rule(Java, TrailingWhitespace).Enabled ||
			policy.Rule(Go, MaxLineLength).Threshold != 0 {
			t.Fatal("inline and dotted configuration forms disagree")
		}
	})
	t.Run("invalid", func(t *testing.T) {
		const marker = "PRIVATE_CONFIG_MARKER"
		for _, test := range []struct {
			name string
			data string
			line int
		}{
			{"unknown", "\n" + marker + " = 1", 2},
			{"wrong register", "\nMAX_LINE_LENGTH = 81", 2},
			{"language register", "\n[languages.GO]\nmax_line_length = 81", 2},
			{"unknown language", "\n[languages." + marker + "]", 2},
			{"duplicate", "max_line_length = 81\nmax_line_length = 82", 2},
			{"nested threshold", "\n[max_line_length]\nvalue = 80", 2},
			{"threshold type", "\nmax_line_length = \"" + marker + "\"", 2},
			{"negative threshold", "\nmax_line_length = -1", 2},
			{"threshold range", "\nmax_line_length = 2147483648", 2},
			{"no threshold", "\ntrailing_whitespace = 80", 2},
			{"malformed input", "\nmax_line_length = { " + marker, 2},
			{"invalid flag", "\nenabled.max_line_length = 1", 2},
			{"invalid severity", "\nseverity.max_line_length = \"" + marker + "\"", 2},
			{"nested secret", "[languages.go]\nenabled = { " + marker + " = false }", 2},
			{"array table", "\n[[enabled]]", 2},
		} {
			t.Run(test.name, func(t *testing.T) {
				cwd := t.TempDir()
				writeTestConfig(t, cwd, test.data)
				_, err := LoadPolicy(cwd)
				if err == nil {
					t.Fatal("accepted invalid TOML")
				}
				message := err.Error()
				if !strings.Contains(message, "config.toml") || !strings.Contains(message, fmt.Sprintf("line %d", test.line)) {
					t.Fatalf("diagnostic has no configuration location: %s", message)
				}
				if strings.Contains(message, marker) {
					t.Fatalf("diagnostic leaks the contents of the configuration: %s", message)
				}
			})
		}
	})
}

func TestStaticConfigFileSafety(t *testing.T) {
	t.Run("symlink directory", func(t *testing.T) {
		cwd, actual := t.TempDir(), t.TempDir()
		writeTestConfig(t, actual, "max_line_length = 89")
		if err := os.Symlink(filepath.Join(actual, ".marinadoreview"), filepath.Join(cwd, ".marinadoreview")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPolicy(cwd); err == nil {
			t.Fatal("followed a directory symlink")
		}
	})
	t.Run("symlink file", func(t *testing.T) {
		cwd := t.TempDir()
		directory := filepath.Join(cwd, ".marinadoreview")
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, "actual.toml"), []byte("max_line_length = 89"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("actual.toml", filepath.Join(directory, "config.toml")); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPolicy(cwd); err == nil {
			t.Fatal("followed a file symlink")
		}
	})
	t.Run("directory as file", func(t *testing.T) {
		cwd := t.TempDir()
		if err := os.MkdirAll(filepath.Join(cwd, ".marinadoreview", "config.toml"), 0700); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPolicy(cwd); err == nil {
			t.Fatal("accepted a directory as a configuration file")
		}
	})
	t.Run("FIFO", func(t *testing.T) {
		cwd := t.TempDir()
		directory := filepath.Join(cwd, ".marinadoreview")
		if err := os.Mkdir(directory, 0700); err != nil {
			t.Fatal(err)
		}
		if err := unix.Mkfifo(filepath.Join(directory, "config.toml"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadPolicy(cwd); err == nil {
			t.Fatal("accepted a FIFO as a configuration file")
		}
	})
	t.Run("input cap", func(t *testing.T) {
		cwd := t.TempDir()
		writeTestConfig(t, cwd, strings.Repeat("# ignored\n", 8192))
		if _, err := LoadPolicy(cwd); err == nil {
			t.Fatal("accepted a configuration over 64 KiB")
		}
	})
}

func TestStaticConfigExample(t *testing.T) {
	example := ConfigExample()
	if !reflect.DeepEqual(loadTestPolicy(t, example), DefaultPolicy()) {
		t.Fatal("copying the documented example changed the defaults")
	}
	var uncommented strings.Builder
	for _, line := range strings.Split(example, "\n") {
		field := strings.TrimPrefix(line, "# ")
		if strings.Contains(field, " = ") {
			uncommented.WriteString(field)
			uncommented.WriteByte('\n')
		}
	}
	if !reflect.DeepEqual(loadTestPolicy(t, uncommented.String()), DefaultPolicy()) {
		t.Fatal("uncommented settings disagree with the defaults")
	}
	defaults := DefaultPolicy()
	for _, rule := range RuleIDs() {
		key := strings.ToLower(string(rule))
		setting := defaults.Rule(Go, rule)
		if !strings.Contains(example, fmt.Sprintf("# enabled.%s = %t", key, setting.Enabled)) ||
			!strings.Contains(example, fmt.Sprintf("# severity.%s = %q", key, setting.Severity)) {
			t.Errorf("example is missing the default fields for %s", rule)
		}
	}
	for key, value := range map[string]int{
		"max_line_length": 120, "max_consecutive_blank_lines": 2,
		"max_file_lines": 500, "max_function_lines": 60, "max_cyclomatic_complexity": 15,
		"max_nesting_depth": 3, "max_parameters": 5, "max_boolean_operators": 3,
	} {
		if !strings.Contains(example, fmt.Sprintf("# %s = %d", key, value)) {
			t.Errorf("example is missing default %s", key)
		}
	}
}

func loadTestPolicy(t *testing.T, data string) Policy {
	t.Helper()
	cwd := t.TempDir()
	writeTestConfig(t, cwd, data)
	policy, err := LoadPolicy(cwd)
	if err != nil {
		t.Fatal(err)
	}
	return policy
}

func writeTestConfig(t *testing.T, cwd, data string) {
	t.Helper()
	directory := filepath.Join(cwd, ".marinadoreview")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, "config.toml"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
