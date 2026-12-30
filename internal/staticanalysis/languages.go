package staticanalysis

import (
	"context"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

// Language uses the same identifier in configuration and reports.
type Language string

// These names are shared by reports and per-language configuration.
const (
	CSharp     Language = "csharp"
	Go         Language = "go"
	Java       Language = "java"
	JavaScript Language = "javascript"
	Rust       Language = "rust"
	TypeScript Language = "typescript"
)

type structuralAdapter struct {
	identity string
	parse    func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error)
}

var structuralAdapters = map[Language]structuralAdapter{
	CSharp: {"csharp-cst/v1", parseCSharpMetrics},
	Go: {"go-ast/v1", func(ctx context.Context, source *review.SourceSnapshot, _ string) (sourceMetrics, error) {
		return parseGoMetrics(ctx, source)
	}},
	Java:       {"java-cst/v1", parseJavaMetrics},
	JavaScript: {"javascript-cst/v1", parseJavaScriptMetrics},
	Rust:       {"rust-cst/v1", parseRustMetrics},
	TypeScript: {"typescript-cst/v1", parseTypeScriptMetrics},
}

// Compound file extensions must take priority over shorter suffixes.
var languageSuffixes = [...]struct {
	suffix   string
	language Language
}{
	{".d.ts", TypeScript},
	{".java", Java},
	{".cjs", JavaScript},
	{".csx", CSharp},
	{".cts", TypeScript},
	{".jsx", JavaScript},
	{".mjs", JavaScript},
	{".mts", TypeScript},
	{".tsx", TypeScript},
	{".cs", CSharp},
	{".go", Go},
	{".js", JavaScript},
	{".rs", Rust},
	{".ts", TypeScript},
}

// DetectLanguage selects the policy key from a repository path alone.
func DetectLanguage(path string) Language {
	language, _ := matchLanguage(path)
	return language
}

func matchLanguage(path string) (Language, string) {
	path = strings.ToLower(path)
	for _, entry := range languageSuffixes {
		if strings.HasSuffix(path, entry.suffix) {
			return entry.language, entry.suffix
		}
	}
	return "", ""
}

// SupportedLanguages returns unique configuration keys in alphabetical order.
func SupportedLanguages() []Language {
	var languages []Language
	for _, entry := range languageSuffixes {
		if !slices.Contains(languages, entry.language) {
			languages = append(languages, entry.language)
		}
	}
	slices.Sort(languages)
	return languages
}

// IsSupportedLanguage checks that a configuration key matches the canonical spelling.
func IsSupportedLanguage(language Language) bool {
	for _, entry := range languageSuffixes {
		if entry.language == language {
			return true
		}
	}
	return false
}
