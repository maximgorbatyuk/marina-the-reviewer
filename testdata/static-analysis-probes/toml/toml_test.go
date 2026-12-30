package probe

import (
	"errors"
	"strings"
	"testing"

	burnt "github.com/BurntSushi/toml"
	pelletier "github.com/pelletier/go-toml/v2"
)

func TestMapDecoders(t *testing.T) {
	decoders := map[string]func(string, *map[string]any) error{
		"pelletier":  func(s string, out *map[string]any) error { return pelletier.Unmarshal([]byte(s), out) },
		"burntsushi": func(s string, out *map[string]any) error { _, err := burnt.Decode(s, out); return err },
	}
	for name, decode := range decoders {
		t.Run(name, func(t *testing.T) {
			input := "max_file_lines = 0\nMAX_LINE_LENGTH = 99\nenabled.todo_fixme = false\n[languages.go]\nmax_file_lines = 650\n"
			var m map[string]any
			if err := decode(input, &m); err != nil {
				t.Fatal(err)
			}
			if m["max_file_lines"] != int64(0) || m["MAX_LINE_LENGTH"] != int64(99) ||
				m["enabled"].(map[string]any)["todo_fixme"] != false ||
				m["languages"].(map[string]any)["go"].(map[string]any)["max_file_lines"] != int64(650) {
				t.Fatalf("lost key spelling or primitive type: %#v", m)
			}
			for _, input := range []string{"max_file_lines = 1\nmax_file_lines = 2", "max_file_lines = ["} {
				if err := decode(input, &m); err == nil {
					t.Fatal("malformed TOML was accepted")
				}
			}
			m = nil
			if err := decode("", &m); err != nil || len(m) != 0 {
				t.Fatal("empty TOML did not produce an empty map")
			}
			m = nil
			if err := decode("max_file_lines = 2.0", &m); err != nil || m["max_file_lines"] != float64(2) {
				t.Fatal("floating-point input lost its type")
			}
		})
	}
}

func TestStrictFields(t *testing.T) {
	var target struct {
		MaxFileLines *int `toml:"max_file_lines"`
	}
	const unknown = "max_file_lines = 20\nunknown_rule = 'marker'\n"
	err := pelletier.NewDecoder(strings.NewReader(unknown)).DisallowUnknownFields().Decode(&target)
	var unknownFields *pelletier.StrictMissingError
	if !errors.As(err, &unknownFields) || len(unknownFields.Errors) != 1 {
		t.Fatalf("strict decoder: %T %v", err, err)
	}
	line, _ := unknownFields.Errors[0].Position()
	if line != 2 {
		t.Fatalf("unknown field at line %d, want 2", line)
	}
	meta, err := burnt.Decode(unknown, &target)
	if err != nil || len(meta.Undecoded()) != 1 || meta.Undecoded()[0].String() != "unknown_rule" {
		t.Fatalf("Undecoded: %v, %v", meta.Undecoded(), err)
	}
	err = pelletier.NewDecoder(strings.NewReader("MAX_FILE_LINES = 10")).DisallowUnknownFields().Decode(&target)
	if err != nil || target.MaxFileLines == nil || *target.MaxFileLines != 10 {
		t.Fatalf("expected strict tagged decoder to accept uppercase spelling: %v", err)
	}
}
