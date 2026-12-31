package staticanalysis

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestPinnedJSXRuntime(t *testing.T) {
	const base = "export const view = <main />;\n"
	const head = "import React from 'react';\n" + base
	for _, test := range []struct {
		name, config, source string
		status               Status
		want                 int
	}{
		{"automatic", "{\n // pinned config\n \"compilerOptions\": {\"jsx\": \"react-jsx\",},\n}", head, Complete, 1},
		{"classic", `{"compilerOptions":{"jsx":"react"}}`, head, Complete, 0},
		{"inherited", `{"extends":"external/tsconfig","compilerOptions":{"jsx":"react-jsx"}}`, head, Partial, 0},
		{"pragma", `{"compilerOptions":{"jsx":"react-jsx"}}`, "/** @jsxRuntime classic */\n" + head, Complete, 0},
		{"explicit", `{"compilerOptions":{"jsx":"react-jsx"}}`, head + "export const version = React.version;\n", Complete, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			writeFixtureSource(t, filepath.Join(repo, "tsconfig.json"), test.config)
			path := filepath.Join(repo, "view.tsx")
			writeFixtureSource(t, path, base)
			before := commitFixture(t, repo, "base")
			writeFixtureSource(t, path, test.source)
			after := commitFixture(t, repo, "head")
			report := runPinnedTypeAdapter(t, repo, before, after, TypeScript, map[RuleID]int{UnusedImport: 0})
			if report.Status != test.status || len(report.Findings) != test.want {
				t.Fatalf("want %s with %d findings, got %s %+v", test.status, test.want, report.Status, report.Findings)
			}
		})
	}
}

func TestPinnedJestJSXProfile(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "babel.config.json"), `{"presets":[["@babel/preset-react",{"runtime":"automatic"}]]}`)
	writeFixtureSource(t, filepath.Join(repo, "jest.config.json"), `{"transform":{"^.+\\.jsx?$":"babel-jest"}}`)
	source := filepath.Join(repo, "widget.test.jsx")
	writeFixtureSource(t, source, "export const view = <main />;\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, source, "import React from 'react';\nexport const view = <main />;\n")
	head := commitFixture(t, repo, "head")
	policy := map[RuleID]int{UnusedImport: 0}
	report := runPinnedTypeAdapter(t, repo, base, head, JavaScript, policy)
	if report.Status != Complete || len(report.Findings) != 1 {
		t.Fatalf("expected proven JSX profile for the test source: %s %+v", report.Status, report.Findings)
	}
	writeFixtureSource(t, filepath.Join(repo, "jest.config.json"), `{"preset":"external-test-preset"}`)
	head = commitFixture(t, repo, "conflicting test profile")
	report = runPinnedTypeAdapter(t, repo, base, head, JavaScript, policy)
	if report.Status != Partial || len(report.Findings) != 0 {
		t.Fatalf("missing unverified Jest transformation: %s %+v", report.Status, report.Findings)
	}
}

func TestPinnedDeclarativeCracoJSXProfile(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "package.json"), `{"scripts":{"build":"craco build"}}`)
	config := filepath.Join(repo, "craco.config.js")
	const declarative = `module.exports = {babel: {presets: [['@babel/preset-react', {runtime: 'automatic'}]]}};`
	if raw := webLiteralConfig(t.Context(), declarative); webCracoRuntime(raw) != jsxAutomatic {
		t.Fatalf("failed to read declarative syntax: %s", raw)
	}
	writeFixtureSource(t, config, declarative)
	source := filepath.Join(repo, "widget.jsx")
	writeFixtureSource(t, source, "export const view = <main />;\n")
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, source, "import React from 'react';\nexport const view = <main />;\n")
	head := commitFixture(t, repo, "head")
	policy := map[RuleID]int{UnusedImport: 0}
	report := runPinnedTypeAdapter(t, repo, base, head, JavaScript, policy)
	if report.Status != Complete || len(report.Findings) != 1 {
		t.Fatalf("expected a pinned declarative runtime: %s %+v, context=%+v", report.Status, report.Coverage, report.Context)
	}
	writeFixtureSource(t, config, declarative+"\nmodule.exports.babel = readOtherConfig();\n")
	head = commitFixture(t, repo, "computed config")
	report = runPinnedTypeAdapter(t, repo, base, head, JavaScript, policy)
	if report.Status != Partial || len(report.Findings) != 0 {
		t.Fatalf("computed config was treated as proven: %s %+v", report.Status, report.Findings)
	}
}

func TestStaticWebSemanticEvidence(t *testing.T) {
	for _, ext := range []string{".mjs", ".tsx"} {
		t.Run(ext, func(t *testing.T) {
			const flag = `
function existing() {
  let stillUnused = 0;
  return ordinary();
}

`
			const imports = `import { oldUnused, ordinary } from "./provider.js";
import "./effects.js";
import { exposed } from "./provider.js";
export { exposed };`
			const newSource = `
function changed(input) {
  let unread = 1;
  let observed = input;
  observed = observed;
  if (!!input === true) ordinary();
  return observed;
  ordinary(1);
}

function early(input) {
  if (input) { return 1; }
  else { const inner = 2; return inner; }
}

function controls(input) {
  let retained = 1;
  let overwritten;
  overwritten = input;
  let copied = ordinary();
  const callback = () => retained + copied;
  if (input) {
    const retained = ordinary();
    copied = retained;
  } else {
    ordinary(callback());
  }
  while (ordinary()) {
    if (copied) break;
    ordinary(copied);
  }
  return overwritten + copied;
}
`
			const dynamic = `import { privateValue } from "./provider.js";
function uncertain(input) {
  let dynamicValue = input;
  eval("ordinary(dynamicValue, privateValue)");
  input = input;
  if (input === true) return 1;
  else ordinary();
  if (ordinary()) return 2;
  ordinary();
  this.property = this.property;
}
`
			baseSource := imports + flag
			headSource := strings.Replace(imports, "oldUnused, ordinary", "oldUnused, ordinary, unusedImport", 1) + flag + newSource
			if ext == ".tsx" {
				headSource += `
import type { Packet } from "./props";
import { Badge } from "./widgets";
function typed(p: Packet, maybe: boolean | null) {
  const label = <Badge packet={p}/>;
  if (maybe === false) ordinary();
  return label;
}
`
			}
			repo := t.TempDir()
			fixtureGit(t, repo, "init", "-q")
			write := func(file, text string) { writeFixtureSource(t, filepath.Join(repo, file), text) }
			write("sample"+ext, baseSource)
			write("provider.js", "export const oldUnused = 0, unusedImport = 0, exposed = 0, privateValue = 0;\nexport function ordinary() { return 1; }\n")
			write("effects.js", "void 1;\n")
			write("props.ts", "export interface Packet { name: string }\n")
			write("widgets.tsx", "export function Badge(_: unknown) { return <span/>; }\n")
			base := commitFixture(t, repo, "base")
			write("sample"+ext, headSource)
			write("dynamic"+ext, dynamic)
			head := commitFixture(t, repo, "head")
			snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
			if err != nil {
				t.Fatal(err)
			}
			selection, err := Select(t.Context(), snapshot)
			if err != nil {
				t.Fatal(err)
			}
			want := map[RuleID]string{
				"UNREACHABLE_CODE": "ordinary(1)", "SELF_ASSIGNMENT": "observed = observed", "UNUSED_VARIABLE": "unread",
				"UNUSED_IMPORT": "unusedImport", "REDUNDANT_BOOLEAN_COMPARISON": "!!input === true", "UNNECESSARY_ELSE": "else { const inner",
			}
			policy := DefaultPolicy()
			lang := DetectLanguage("sample" + ext)
			for _, id := range RuleIDs() {
				setting := policy.Rule(lang, id)
				_, setting.Enabled = want[id]
				policy.Rules[lang][id] = setting
			}
			report, err := selection.Analyze(t.Context(), policy)
			if err != nil {
				t.Fatal(err)
			}
			for _, finding := range report.Findings {
				match, ok := want[finding.RuleID]
				if finding.Path != "sample"+ext || !ok || !strings.Contains(strings.Split(headSource, "\n")[finding.Range.StartLine-1], match) {
					t.Errorf("unexpected semantic finding: %+v", finding)
				}
				delete(want, finding.RuleID)
			}
			if len(want) > 0 {
				t.Errorf("semantic findings missing: %v", want)
			}
			if report.Status != Partial {
				t.Errorf("dynamic lookup should give partial coverage, got %+v", report.Coverage)
			}
		})
	}
}

func TestStaticWebSemanticScopes(t *testing.T) {
	const source = `import { missing, Widget as Kept, shadow, forwarded } from "./provider";
import type * as Models from "./models";
import type { factory } from "./models";
import "./effects";
export { forwarded as PublicName };
type Result = typeof factory;
type Entity = Models.Inner.Entity;
function trace(input: unknown, shadow: string, nullable: boolean | null) {
  let unused = input;
  let written;
  ({written} = input as object);
  let observed = 1;
  const readLater = () => observed;
  {
    let observed = 2;
    observed = observed + 1;
  }
  render(<Kept/>);
  use(shadow, readLater());
  try {
    try { readLater(); } finally { throw new Error("skip"); }
    unreachable();
  } catch {
    reachable();
  }
  if (typeof input === "boolean" && input === false) use(input);
  if (nullable === false) use(nullable);
}
`
	metrics, err := parseTypeScriptMetrics(t.Context(), &review.SourceSnapshot{Content: source}, ".tsx")
	if err != nil || !metrics.complete || len(metrics.functions) != 2 {
		t.Fatalf("semantic parse: %+v, %v", metrics, err)
	}
	want := map[string]RuleID{
		"missing": UnusedImport, "shadow": UnusedImport, "unused": UnusedVariable, "written": UnusedVariable,
		"unreachable();": UnreachableCode, "input === false": RedundantBooleanComparison,
	}
	for _, issue := range append(metrics.semanticIssues, metrics.functions[0].semanticIssues...) {
		line := strings.Split(source, "\n")[issue.position.StartLine-1]
		actual := line[issue.position.StartColumn-1 : issue.position.EndColumn-1]
		if want[actual] != issue.rule {
			t.Errorf("unexpected evidence for %q: %+v", actual, issue)
		}
		delete(want, actual)
	}
	if len(want) != 0 {
		t.Errorf("missing scoped evidence: %v", want)
	}
	if metrics.functions[0].limitation(RedundantBooleanComparison) != "web_boolean_operand_unproven" {
		t.Error("nullable operator should leave a coverage limitation")
	}
}

func TestStaticWebSemanticOccurrenceContexts(t *testing.T) {
	const before = `function stores(input, item) {
  if (input) {
    item = item;
    side(1);
  } else {
    side(2);
  }
}
function movedUse(input) {
  if (input) {
    let unused = 1;
    side(1);
  } else {
    let unused = 2;
    side(unused);
  }
}
`
	const after = `function stores(input, item) {
  if (input) {
    side(1);
  } else {
    item = item;
    side(2);
  }
}
function movedUse(input) {
  if (input) {
    let unused = 1;
    side(unused);
  } else {
    let unused = 2;
    side(2);
  }
}
`
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	write := func(name, source string) { writeFixtureSource(t, filepath.Join(repo, name), source) }
	write("contexts.mjs", before)
	write("provider.mjs", "export function _Card() {}\nexport function _Widget() {}\nexport function draw() {}\nexport function unused() {}\n")
	base := commitFixture(t, repo, "base")
	write("contexts.mjs", after)
	write("render.tsx", `/** @jsx draw */
import { _Card, draw, unused } from "./provider.mjs";
export function render() { return <_Card/>; }
`)
	write("other.jsx", `/** @jsx Tools.draw */
import * as Tools from "./provider.mjs";
import { _Widget } from "./provider.mjs";
export function render() { return <_Widget/>; }
`)
	write("no-elements.tsx", `/** @jsx draw */
import { draw } from "./provider.mjs";
export const count = 0;
`)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selected, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	for _, language := range []Language{JavaScript, TypeScript} {
		for id, setting := range policy.Rules[language] {
			setting.Enabled = id == SelfAssignment || id == UnusedVariable || id == UnusedImport
			policy.Rules[language][id] = setting
		}
	}
	report, err := selected.Analyze(t.Context(), policy)
	if err != nil || report.Status != Complete {
		t.Fatalf("semantic comparison: %+v, %v", report, err)
	}
	want := map[string]map[RuleID][2]int{
		"contexts.mjs":    {SelfAssignment: {5, 5}, UnusedVariable: {14, 9}},
		"render.tsx":      {UnusedImport: {2, 23}},
		"no-elements.tsx": {UnusedImport: {2, 10}},
	}
	for _, finding := range report.Findings {
		if want[finding.Path][finding.RuleID] != [2]int{finding.Range.StartLine, finding.Range.StartColumn} {
			t.Errorf("unexpected semantic occurrence: %+v", finding)
		}
		delete(want[finding.Path], finding.RuleID)
	}
	for name, missing := range want {
		if len(missing) != 0 {
			t.Errorf("missing semantic occurrences in %s: %v", name, missing)
		}
	}
}
