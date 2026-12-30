package staticanalysis

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticTypeScope(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	write := func(path, text string) {
		full := filepath.Join(repo, path)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		writeFixtureSource(t, full, text)
	}
	write("first/widget.go", `package model
type Service struct{}
type Logger struct{}
type Widget struct{ service Service }
func (Widget) Start(Flag) {}
func NewWidget(service Service) Widget { return Widget{service: service} }
`)
	write("first/methods.go", `package model
type Flag = bool
func (Widget) Stop() {}
type Other struct{}
func (Other) Move() {}
`)
	write("second/widget.go", `package model
type Widget struct{}
func (Widget) A() {}
func (Widget) B() {}
func (Widget) C() {}
`)
	base := commitFixture(t, repo, "base")
	write("first/widget.go", `package model
type Service struct{}
type Logger struct{}
type Widget struct {
	service, secondary Service
	logger *Logger
}
func (Widget) Start(Flag, bool) {}
func (Widget) Stop() {}
func (Widget) Resume() {}
func (Other) Move() {}
func NewWidget(service Service, logger *Logger) Widget { return Widget{service: service, logger: logger} }
`)
	write("first/methods.go", `package model
type Flag = bool
type Other struct{}
`)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	expected := map[RuleID][2]int{
		"MAX_METHODS_PER_TYPE": {2, 3}, "MAX_FIELDS_PER_TYPE": {1, 3}, "MAX_DEPENDENCIES_PER_TYPE": {1, 2},
		"MAX_REFERENCED_TYPES": {1, 2}, "MAX_BOOLEAN_PARAMETERS": {1, 2},
	}
	for id, values := range expected {
		setting := policy.Rule(Go, id)
		setting.Threshold = values[0]
		policy.Rules[Go][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || len(result.Findings) != len(expected) {
		t.Fatalf("unexpected report %s with findings %+v: %v", result.Status, result.Findings, err)
	}
	for _, finding := range result.Findings {
		values, exists := expected[finding.RuleID]
		if !exists || finding.Base == nil || finding.Head == nil || *finding.Base != values[0] || *finding.Head != values[1] ||
			finding.Path != "first/widget.go" || finding.DeclaringType != "Widget" {
			t.Errorf("unexpected finding: %+v", finding)
		}
		delete(expected, finding.RuleID)
	}
}

func TestStaticUnavailableTypeScope(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	write := func(name, content string) {
		writeFixtureSource(t, filepath.Join(repo, name), content)
	}
	write("App.csproj", "<Project />\n")
	write("Unavailable.cs", "\x00opaque\n")
	write("Partial.cs", "namespace App; partial class Packet { void Existing() {} }\n")
	write("Ordinary.cs", "namespace App; class Ordinary { int x; }\n")
	base := commitFixture(t, repo, "base")
	write("Partial.cs", "namespace App; partial class Packet { void Existing() {} void Added() {} }\n")
	write("Ordinary.cs", "namespace App; class Ordinary { int x, y; }\n")
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for _, id := range []RuleID{MaxFieldsPerType, MaxMethodsPerType} {
		setting := policy.Rule(CSharp, id)
		setting.Threshold = 1
		policy.Rules[CSharp][id] = setting
	}
	report, err := selection.Analyze(t.Context(), policy)
	if err != nil || report.Status != Partial || report.Context == nil || len(report.Context.Missing) != 2 || len(report.Findings) != 1 {
		t.Fatalf("unavailable supplemental source was not isolated: %+v, %v", report, err)
	}
	finding := report.Findings[0]
	if finding.RuleID != MaxFieldsPerType || finding.Path != "Ordinary.cs" || finding.Base == nil || *finding.Base != 1 || finding.Head == nil || *finding.Head != 2 {
		t.Fatalf("unexpected finding in the complete type: %+v", finding)
	}
	for _, file := range report.Coverage {
		if file.Path == "Partial.cs" && (file.Status != "limited" || file.Reason != "type_context_incomplete") {
			t.Fatalf("partial class coverage: %+v", file)
		}
	}
}

func TestStaticTypeScopeAcrossConfigurations(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	write := func(name, content string) {
		full := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		writeFixtureSource(t, full, content)
	}
	write("platform/item.go", "package platform\ntype Item struct{}\n")
	write("csharp/Old.csproj", "<Project />\n")
	write("csharp/First.cs", "// Base\n\nnamespace Scope; partial class Item { void Existing() {} int left, right; }\n")
	write("csharp/Second.cs", "namespace Scope; partial class Item {}\n")
	write("external/External.csproj", "<Project />\n")
	write("external/Part.cs", "partial class Hidden { void Existing() {} }\n")
	write("external/Omitted.cs", "/*"+strings.Repeat("pinned comment ", 30)+"*/\npartial class Hidden { void One() {} void Two() {} }\n")
	base := commitFixture(t, repo, "base")
	write("platform/mode_linux.go", "package platform\nfunc (Item) Read() {}\n")
	write("platform/mode_windows.go", "package platform\nfunc (Item) Write() {}\n")
	write("csharp/First.cs", "// A different comment\n\nnamespace Scope; partial class Item { void Existing() {} int left, right; }\n")
	write("csharp/Second.cs", "namespace Scope; partial class Item { void Added() {} }\n")
	write("external/Part.cs", "partial class Hidden { void Existing() {} void Added() {} }\n")
	if err := os.Rename(filepath.Join(repo, "csharp/Old.csproj"), filepath.Join(repo, "csharp/New.csproj")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "external/Omitted.cs")); err != nil {
		t.Fatal(err)
	}
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head, MaxFileBytes: 256})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for _, language := range []Language{Go, CSharp} {
		for _, id := range []RuleID{MaxMethodsPerType, MaxFieldsPerType} {
			setting := policy.Rule(language, id)
			setting.Threshold = 1
			policy.Rules[language][id] = setting
		}
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Partial || len(result.Findings) != 1 {
		t.Fatalf("expected one proven type regression: %+v (%v)", result.Findings, err)
	}
	finding := result.Findings[0]
	if finding.Path != "csharp/Second.cs" || finding.RuleID != MaxMethodsPerType || finding.Base == nil || *finding.Base != 1 ||
		finding.Head == nil || *finding.Head != 2 || len(finding.Related) != 1 || finding.Related[0].Path != "csharp/First.cs" {
		t.Fatalf("type regression anchored on the wrong declaration: %+v", finding)
	}
	for _, file := range result.Coverage {
		if strings.HasPrefix(file.Path, "platform/") && file.Reason != "go_build_constraint_unresolved" {
			t.Errorf("configuration gap was lost: %+v", file)
		}
		if file.Path == "external/Part.cs" && file.Reason != "type_context_incomplete" {
			t.Errorf("unavailable old part did not limit the type: %+v", file)
		}
	}
}

func TestStaticTypeScriptReferencesJavaScriptContext(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "services.js"), "export class Reader {}\nexport class Writer {}\nclass Private {}\n")
	client := filepath.Join(repo, "client.ts")
	const imports = "import { Reader, Writer } from './services.js';\n"
	writeFixtureSource(t, client, imports+"export class Client { read: Reader; }\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, client, imports+"export class Client { read: Reader; write: Writer; }\n")
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for _, id := range []RuleID{MaxDependenciesPerType, MaxReferencedTypes} {
		setting := policy.Rule(TypeScript, id)
		setting.Threshold = 1
		policy.Rules[TypeScript][id] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || result.CheckedFiles != 1 || len(result.Findings) != 2 {
		t.Fatalf("invalid imported type evidence: %+v (%v)", result.Findings, err)
	}
	for _, finding := range result.Findings {
		if finding.Path != "client.ts" || finding.Base == nil || *finding.Base != 1 || finding.Head == nil || *finding.Head != 2 ||
			finding.RuleID != MaxDependenciesPerType && finding.RuleID != MaxReferencedTypes {
			t.Errorf("invalid imported type measurement: %+v", finding)
		}
	}
}

func TestGoReferencedTypesInExpressions(t *testing.T) {
	const declarations = "package sample\ntype A struct{}\ntype B struct{}\ntype C struct{}\nfunc example[T any]() {}\n"
	source := func(body string) map[string]string {
		return map[string]string{"sample.go": declarations + "func (*A) run() { " + body + " }\n"}
	}
	policy := DefaultPolicy()
	for id, setting := range policy.Rules[Go] {
		setting.Enabled = id == MaxReferencedTypes
		if setting.Enabled {
			setting.Threshold = 1
		}
		policy.Rules[Go][id] = setting
	}
	for _, tc := range []struct {
		name, head string
		want       int
	}{
		{"new", "_ = new(B); _ = new(C)", 2},
		{"make", "_ = make([]B, 1); _ = make([]C, 2)", 2},
		{"composite", "_ = B{}; _ = C{}", 2},
		{"declarations", "var b B; var c C; _, _ = b, c", 2},
		{"generic instances", "example[B](); example[C]()", 2},
		{"deduplication", "_ = new(B); _ = B{}", 0},
		{"self references", "_ = new(A); _ = new(B)", 0},
		{"shadowed builtins", "new, make := func(int) int { return 0 }, func(int) int { return 0 }; B, C := 1, 2; _, _ = new(B), make(C)", 0},
		{"new with values", "B, C := 1, 2; _, _ = new(B), new(C)", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := pinnedStructuralResult(t, source("_ = B{}"), source(tc.head), policy)
			if tc.want == 0 {
				if len(result.Findings) != 0 {
					t.Fatalf("unexpected findings %+v", result.Findings)
				}
				return
			}
			if result.Status != Complete || len(result.Findings) != 1 {
				t.Fatalf("status %s, findings %+v", result.Status, result.Findings)
			}
			f := result.Findings[0]
			if f.RuleID != MaxReferencedTypes || f.DeclaringType != "A" || f.Head == nil || *f.Head != tc.want ||
				f.Base == nil || *f.Base != 1 || f.Delta == nil || *f.Delta != 1 || f.Threshold == nil || f.Threshold.Value != 1 {
				t.Errorf("incorrect measurement: %+v", f)
			}
		})
	}
}

func TestGoReferencedTypesInAllocationAcrossFiles(t *testing.T) {
	policy := DefaultPolicy()
	for id, setting := range policy.Rules[Go] {
		setting.Enabled = id == MaxReferencedTypes
		if setting.Enabled {
			setting.Threshold = 1
		}
		policy.Rules[Go][id] = setting
	}
	const types = "package sample\ntype B struct{}\ntype C struct{}\n"
	const header = "package sample\ntype A struct{}\n"
	result := pinnedStructuralResult(t,
		map[string]string{"main.go": header + "func (A) run() { _ = new(B) }\n", "types.go": types},
		map[string]string{"main.go": header + "func (A) run() { _ = new(B); _ = new(C) }\n", "types.go": types}, policy)
	if result.Status != Complete || len(result.Findings) != 1 {
		t.Fatalf("status %s, findings %+v", result.Status, result.Findings)
	}
	f := result.Findings[0]
	if f.Base == nil || *f.Base != 1 || f.Head == nil || *f.Head != 2 {
		t.Fatalf("wrong allocation type delta: %+v", f)
	}
}
