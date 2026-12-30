package staticanalysis

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticWebTypeScope(t *testing.T) {
	for _, tc := range []struct {
		file     string
		language Language
	}{
		{"service.js", JavaScript},
		{"service.ts", TypeScript},
	} {
		t.Run(tc.file, func(t *testing.T) {
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			source := func(current bool) string {
				var text strings.Builder
				if tc.language == TypeScript {
					text.WriteString("type Flag = boolean;\n")
				}
				text.WriteString("export class Service {\n")
				fields, methods := 15, 20
				if current {
					fields, methods = fields+1, methods+1
				}
				for i := range fields {
					fmt.Fprintf(&text, "  field%d = %d;\n", i, i)
				}
				for i := range methods {
					fmt.Fprintf(&text, "  method%d() { return %d; }\n", i, i)
				}
				text.WriteString("}\n")
				if tc.language == TypeScript {
					parameters := "first: Flag"
					if current {
						parameters += ", second: boolean"
					}
					fmt.Fprintf(&text, "function ready(%s) { return first; }\n", parameters)
				} else {
					parameters := "first"
					doc := "/**\n * @param {boolean} first\n * One typed parameter.\n */"
					if current {
						parameters += ", second"
						doc = "/**\n * @param {boolean} first\n * @param {boolean} second\n */"
					}
					fmt.Fprintf(&text, "%s\nfunction ready(%s) { return first; }\n", doc, parameters)
				}
				return text.String()
			}
			file := filepath.Join(repo, tc.file)
			writeFixtureSource(t, file, source(false))
			base := commitFixture(t, repo, "base")
			writeFixtureSource(t, file, source(true))
			head := commitFixture(t, repo, "head")
			snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
			if err != nil {
				t.Fatal(err)
			}
			selected, err := Select(t.Context(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			report, err := selected.Analyze(t.Context(), DefaultPolicy())
			if err != nil {
				t.Fatal(err)
			}
			want := map[RuleID][2]int{
				"MAX_FIELDS_PER_TYPE":  {15, 16},
				"MAX_METHODS_PER_TYPE": {20, 21},
			}
			want["MAX_BOOLEAN_PARAMETERS"] = [2]int{1, 2}
			for _, finding := range report.Findings {
				if counts, exists := want[finding.RuleID]; exists {
					if finding.Base == nil || *finding.Base != counts[0] || finding.Head == nil || *finding.Head != counts[1] {
						t.Errorf("wrong Base/Head type measurement: %+v", finding)
					}
					delete(want, finding.RuleID)
				}
			}
			if len(want) > 0 {
				t.Errorf("missing type measurements: %v", want)
			}
		})
	}
}

func TestStaticWebTypeSyntax(t *testing.T) {
	const source = `import defaultService, { type Source as SourceAlias } from './providers';
import type * as External from '../shared/contracts';
export { SourceAlias as ExportedSource };
export default class Service<T> {
  readonly field!: SourceAlias;
  readonly delayed = new defaultService();
  constructor(private readonly again: SourceAlias, protected last: External.Callback) {}
  run(first: Enabled): Other;
  run(first: Enabled, second: boolean): Other;
  run(first: Enabled, second: boolean = false): Other {
    class Local { nested!: Hidden }
    const value: Other = new Other();
    return value;
  }
}
type Enabled = boolean;
interface Other {
  first: number;
  second: SourceAlias;
  run(value: Enabled): number;
}
type Inline = { ready: boolean; run(next: Other): void; }
`
	report, err := parseTypeScriptMetrics(t.Context(), &review.SourceSnapshot{Content: source}, ".ts")
	if err != nil || !report.complete || len(report.types) != 4 || len(report.functions) != 2 {
		t.Fatalf("unexpected Web type syntax: %+v, %v", report, err)
	}
	service := report.types[0]
	if service.name != "Service" || service.position.StartLine != 4 || service.fields != 4 || len(service.methods) != 2 {
		t.Fatalf("constructor properties, overloads, or position are incorrect: %+v", service)
	}
	for _, ref := range []string{"./providers#Source", "../shared/contracts#Callback"} {
		if !slices.Contains(service.dependencies, ref) {
			t.Errorf("missing direct dependency %q: %+v", ref, service.dependencies)
		}
	}
	for _, ref := range []string{"./providers#Source", "./providers#default", "Other"} {
		if !slices.Contains(service.references, ref) {
			t.Errorf("missing referenced type %q: %+v", ref, service.references)
		}
	}
	if slices.Contains(service.dependencies, "Other") || slices.Contains(service.references, "Hidden") {
		t.Errorf("method/nested-type evidence leaked: %+v", service)
	}
	if nested := report.types[1]; nested.name != "Service.run.Local" || !slices.Contains(nested.references, "Hidden") {
		t.Errorf("nested type missing its lexical scope: %+v", nested)
	}
	if part := report.types[2]; part.name != "Other" || part.fields != 2 || len(part.methods) != 1 {
		t.Errorf("incorrect interface member measurements: %+v", part)
	}
	if part := report.types[3]; part.name != "Inline" || part.fields != 1 || len(part.methods) != 1 {
		t.Errorf("incorrect object type member measurements: %+v", part)
	}
	if report.typeAliases["export:default"] != "Service" || report.typeAliases["export:ExportedSource"] != "SourceAlias" {
		t.Errorf("export visibility missing: %v", report.typeAliases)
	}
	if run := report.functions[1]; run.values[MaxBooleanParameters] != 2 || run.booleanUnknown != 0 {
		t.Errorf("type alias and direct boolean were not measured: %+v", run)
	}
}

func TestStaticWebBooleanProof(t *testing.T) {
	const ts = `type Flag = boolean;
type Same = Flag;
function exact(a: Same, b: Flag, c: number, d: boolean | string, e: true | false) {}
function uncertain<T>(a: T, b: UnknownType, c: any, d: unknown) {}
function shadow<Flag>(a: Flag, b: boolean) { type Inner = number; function local(x: Inner) {} }
function defaults(a = true, b = 'off') {}
`
	const js = `
/** @param {boolean} flag */
export function named(flag, unknown) {}
/** @param {boolean} flag */
const arrow = flag => flag;
/** @param {boolean} flag */
// Intervening comments cannot annotate the declaration.
function dynamic(flag = false, other) {}
/** @param {boolean} x */
function different(other) {}
`
	for _, tc := range []struct {
		typed  bool
		source string
		values [][2]int
	}{
		{true, ts, [][2]int{{3, 0}, {0, 4}, {1, 1}, {0, 0}, {1, 0}}},
		{false, js, [][2]int{{1, 1}, {1, 0}, {0, 2}, {0, 1}}},
	} {
		source := &review.SourceSnapshot{Content: tc.source}
		var result sourceMetrics
		var err error
		if tc.typed {
			result, err = parseTypeScriptMetrics(t.Context(), source, ".ts")
		} else {
			result, err = parseJavaScriptMetrics(t.Context(), source, ".js")
		}
		if err != nil || !result.complete || len(result.functions) != len(tc.values) {
			t.Fatalf("unexpected boolean parameter fixtures: %+v, %v", result, err)
		}
		for i, function := range result.functions {
			got := [2]int{function.values[MaxBooleanParameters], function.booleanUnknown}
			if got != tc.values[i] {
				t.Errorf("%s proof: got %v, want %v", function.name, got, tc.values[i])
			}
		}
	}
}

func TestStaticWebPinnedTypeReferences(t *testing.T) {
	for _, tc := range []struct {
		suffix   string
		language Language
	}{
		{".js", JavaScript},
		{".ts", TypeScript},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			providers := "export class Storage {}\nexport class Secondary {}\nexport class Renderer {}\nclass Private {}\n"
			if tc.language == TypeScript {
				providers += "namespace Group { export class Private {} }\n"
			}
			provider := filepath.Join(repo, "providers"+tc.suffix)
			writeFixtureSource(t, provider, providers)
			writeFixtureSource(t, filepath.Join(repo, "exports"+tc.suffix), "export { Storage as Primary, Secondary, Renderer } from './providers';\n")
			const imports = "import { Primary as StorageAlias, Secondary, Renderer } from './exports';\n"
			client := filepath.Join(repo, "client"+tc.suffix)
			missing := filepath.Join(repo, "unavailable"+tc.suffix)
			var before, additional, unavailable string
			if tc.language == TypeScript {
				before = "export class Client {\n  current!: StorageAlias;\n  constructor(existing: StorageAlias) {}\n  draw() { return new Renderer(); }\n}\n"
				additional = "  other!: Secondary;\n"
				unavailable = "import { Private } from './providers';\nexport class Missing { field!: Private; }\n"
			} else {
				before = "export class Client {\n  /** @type {StorageAlias} */\n  current;\n  /** @param {StorageAlias} existing */\n  constructor(existing) {}\n  draw() { return new Renderer(); }\n}\n"
				additional = "  /** @type {Secondary} */\n  other;\n"
				unavailable = "import { Private } from './providers';\nexport class Missing {\n  /** @type {Private} */\n  field;\n}\n"
			}
			writeFixtureSource(t, client, imports+before)
			base := commitFixture(t, repo, "base")
			writeFixtureSource(t, client, imports+strings.Replace(before, "  draw()", additional+"  draw()", 1))
			writeFixtureSource(t, missing, unavailable)
			head := commitFixture(t, repo, "head")
			writeFixtureSource(t, provider, "export class Private {}\n")
			snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
			if err != nil {
				t.Fatal(err)
			}
			selected, err := Select(t.Context(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			policy := DefaultPolicy()
			want := map[RuleID][2]int{MaxDependenciesPerType: {1, 2}, MaxReferencedTypes: {2, 3}}
			for id, setting := range policy.Rules[tc.language] {
				limits, enabled := want[id]
				setting.Enabled = enabled
				if enabled {
					setting.Threshold = limits[0]
				}
				policy.Rules[tc.language][id] = setting
			}
			report, err := selected.Analyze(t.Context(), policy)
			if err != nil || report.Status != Partial || report.CheckedFiles != 2 || len(report.Findings) != len(want) {
				t.Fatalf("unexpected pinned type references: %+v, %v", report, err)
			}
			for _, finding := range report.Findings {
				counts, exists := want[finding.RuleID]
				if !exists || finding.Path != "client"+tc.suffix || finding.DeclaringType != "Client" ||
					finding.Base == nil || *finding.Base != counts[0] || finding.Head == nil || *finding.Head != counts[1] {
					t.Errorf("unexpected type reference delta: %+v", finding)
				}
			}
			for _, file := range report.Coverage {
				if file.Path != "unavailable"+tc.suffix {
					continue
				}
				for _, rule := range file.Rules {
					if _, enabled := want[rule.RuleID]; enabled && (rule.Status != "limited" || rule.Reason != "referenced_type_unresolved") {
						t.Errorf("private type incorrectly resolved through a stale or dirty export: %+v", rule)
					}
				}
			}
		})
	}
}

func TestStaticTypeScriptBooleanImport(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	const imports = "import type { Switch as Toggle } from './flags';\n"
	provider := filepath.Join(repo, "flags.ts")
	writeFixtureSource(t, provider, "type Local = boolean;\nexport type Switch = Local;\n")
	client, shadow := filepath.Join(repo, "client.ts"), filepath.Join(repo, "shadow.ts")
	writeFixtureSource(t, client, imports+"type LocalFlag = Toggle;\nexport function ready(first: LocalFlag) {}\n")
	writeFixtureSource(t, shadow, imports+"export function ready<Toggle>(first: Toggle) {}\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, client, imports+"type LocalFlag = Toggle;\nexport function ready(first: LocalFlag, second: Toggle) {}\n")
	writeFixtureSource(t, shadow, imports+"export function ready<Toggle>(first: Toggle, second: boolean) {}\n")
	head := commitFixture(t, repo, "head")
	writeFixtureSource(t, provider, "export type Switch = number;\n")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for id, setting := range policy.Rules[TypeScript] {
		setting.Enabled = id == MaxBooleanParameters
		policy.Rules[TypeScript][id] = setting
	}
	report, err := selected.Analyze(t.Context(), policy)
	if err != nil || report.Status != Partial || len(report.Findings) != 1 {
		t.Fatalf("want one imported boolean delta and one limited shadow: %+v, %v", report, err)
	}
	finding := report.Findings[0]
	if finding.RuleID != MaxBooleanParameters || finding.Path != "client.ts" ||
		finding.Base == nil || *finding.Base != 1 || finding.Head == nil || *finding.Head != 2 {
		t.Errorf("wrong boolean type comparison: %+v", finding)
	}
	for _, file := range report.Coverage {
		if file.Path != "shadow.ts" {
			continue
		}
		for _, rule := range file.Rules {
			if rule.RuleID == MaxBooleanParameters && (rule.Status != "limited" || rule.Reason != "boolean_parameter_type_unproven") {
				t.Errorf("generic shadow incorrectly resolved as an import: %+v", rule)
			}
		}
	}
}
