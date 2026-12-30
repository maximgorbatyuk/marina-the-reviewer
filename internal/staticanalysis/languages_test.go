package staticanalysis

import (
	"slices"
	"testing"
)

func TestStaticLanguageDetection(t *testing.T) {
	tests := []struct {
		path     string
		language Language
		suffix   string
	}{
		{"cmd/tool/main.go", Go, ".go"},
		{"main_test.go", Go, ".go"},
		{"src/Main.java", Java, ".java"},
		{"src/Program.cs", CSharp, ".cs"},
		{"scripts/interactive.csx", CSharp, ".csx"},
		{"src/main.rs", Rust, ".rs"},
		{"src/main.ts", TypeScript, ".ts"},
		{"src/view.tsx", TypeScript, ".tsx"},
		{"src/main.mts", TypeScript, ".mts"},
		{"src/main.cts", TypeScript, ".cts"},
		{"src/module.d.ts", TypeScript, ".d.ts"},
		{"src/module.D.TS", TypeScript, ".d.ts"},
		{"src/main.js", JavaScript, ".js"},
		{"src/view.jsx", JavaScript, ".jsx"},
		{"src/main.mjs", JavaScript, ".mjs"},
		{"src/main.cjs", JavaScript, ".cjs"},
		{"src/Main.JAVA", Java, ".java"},
		{"src/main.GO", Go, ".go"},
		{"src/example.go.py", "", ""},
		{"src/module.ts.bak", "", ""},
		{"example.go/README", "", ""},
		{"example.go/", "", ""},
		{"Makefile", "", ""},
		{".gitignore", "", ""},
		{"", "", ""},
	}
	for _, tt := range tests {
		language, suffix := matchLanguage(tt.path)
		if language != tt.language || suffix != tt.suffix {
			t.Errorf("matchLanguage(%q) = (%q, %q), want (%q, %q)", tt.path, language, suffix, tt.language, tt.suffix)
		}
		if actual := DetectLanguage(tt.path); actual != tt.language {
			t.Errorf("DetectLanguage(%q) = %q, want %q", tt.path, actual, tt.language)
		}
	}
}

func TestStaticSupportedLanguages(t *testing.T) {
	want := []Language{"csharp", "go", "java", "javascript", "rust", "typescript"}
	languages := SupportedLanguages()
	if !slices.Equal(languages, want) {
		t.Fatalf("SupportedLanguages() = %q, want %q", languages, want)
	}
	for _, language := range want {
		if !IsSupportedLanguage(language) {
			t.Errorf("IsSupportedLanguage(%q) = false for supported language", language)
		}
	}
	for _, language := range []Language{"", "Go", "ts", "python"} {
		if IsSupportedLanguage(language) {
			t.Errorf("IsSupportedLanguage(%q) = true for unsupported config key", language)
		}
	}
	languages[0] = "python"
	if actual := SupportedLanguages(); !slices.Equal(actual, want) {
		t.Errorf("changing the returned list changed the registry to %q", actual)
	}
}
