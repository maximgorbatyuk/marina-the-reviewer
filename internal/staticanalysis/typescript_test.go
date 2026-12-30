package staticanalysis

import (
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticTypeScriptMetricDelta(t *testing.T) {
	result := webMetricDelta(t, "sample.mts", TypeScript,
		"export function read(a: number): number;\nexport function read(a: number) { return a; }\n",
		"export function read(a: number, b?: number): number;\nexport function read(a: number, b?: number) { return a + (b ?? 0); }\n")
	assertWebParameterDelta(t, result, TypeScript, "read")
}

func TestStaticTypeScriptSyntaxMetrics(t *testing.T) {
	source := &review.SourceSnapshot{Content: `import type { Item } from './item';
namespace Shape {
  export class Box<T> {
    constructor(readonly items: Item[], private state: T) {}
    render(this: Box<T>, { value }: Item, gate?: boolean): number;
    render(this: Box<T>, { value }: Item, gate?: boolean) {
      // case, if, &&, and ?. in prose
      const normalized = <U>(input: U): U => input;
      if (gate && value) return this.apply?.(normalized(value)) ?? 0;
      return !gate || value ? value : 0;
    }
  }
}
declare function hidden(args: Item): number;
`}
	metrics, err := parseTypeScriptMetrics(t.Context(), source, ".ts")
	if err != nil || !metrics.complete || metrics.codeLines != 13 || len(metrics.functions) != 3 {
		t.Fatalf("unexpected TypeScript source measurement: %+v, %v", metrics, err)
	}
	assertWebFunction(t, metrics.functions[0], "Shape.Box", "constructor", "", Range{4, 5, 4, 61}, 1, 2, 1, 0, 0)
	assertWebFunction(t, metrics.functions[1], "Shape.Box", "render", "", Range{6, 5, 11, 6}, 5, 2, 7, 1, 1)
	assertWebFunction(t, metrics.functions[2], "Shape.Box", "normalized", "render", Range{8, 26, 8, 51}, 1, 1, 1, 0, 0)
}

func TestStaticTypeScriptDialectMetrics(t *testing.T) {
	for _, tc := range []struct {
		suffix, source, name                       string
		parameters, complexity, nesting, operators int
	}{
		{".ts", "export const lookup = <T>(item: T): T => item;\n", "lookup", 1, 1, 0, 0},
		{".mts", "export const lookup = (item?: number) => item ?? 0;\n", "lookup", 1, 2, 0, 0},
		{".cts", "function lookup(item?: number) { return item ?? 0; }\nexport = lookup;\n", "lookup", 1, 2, 0, 0},
		{".tsx", "export const View = <T,>(item: T) => item && item ? <Pane show={!!item}>if || else</Pane> : null;\n", "View", 1, 3, 1, 1},
		{".d.ts", "export declare function lookup(a: number, b: string): void;\nexport declare class Box { run(a: number, b: number): void; }\n", "", 0, 0, 0, 0},
	} {
		t.Run(tc.suffix, func(t *testing.T) {
			result, err := parseTypeScriptMetrics(t.Context(), &review.SourceSnapshot{Content: tc.source}, tc.suffix)
			if err != nil || !result.complete {
				t.Fatalf("unexpected TypeScript dialect result: %+v, %v", result, err)
			}
			if tc.name == "" {
				if len(result.functions) != 0 || result.codeLines != 2 {
					t.Fatalf("declaration file contains a synthetic implementation or missed code lines: %+v", result)
				}
				return
			}
			if len(result.functions) != 1 {
				t.Fatalf("expected one implementation: %+v", result.functions)
			}
			function := result.functions[0]
			assertWebFunction(t, function, "", tc.name, "", function.position, 1, tc.parameters, tc.complexity, tc.nesting, tc.operators)
		})
	}
	tsx := &review.SourceSnapshot{Content: "const View = () => <Pane />;\n"}
	if result, err := parseTypeScriptMetrics(t.Context(), tsx, ".ts"); err != nil || result.complete || result.reason == "" {
		t.Fatalf("a .ts source accepted JSX without TSX grammar: %+v, %v", result, err)
	}
}

func TestStaticTypeScriptLoopsAndOptionalPaths(t *testing.T) {
	source := &review.SourceSnapshot{Content: `function traverse(a: any, items: any[]) {
  for (const item of items) {
    if (item) { while (a) { break; } }
  }
  do { break; } while (a);
  a ||= items;
  return a?.items?.[0]?.(a) ?? 0;
}
`}
	metrics, err := parseTypeScriptMetrics(t.Context(), source, ".ts")
	if err != nil || !metrics.complete || len(metrics.functions) != 1 {
		t.Fatalf("unexpected TypeScript control flow: %+v, %v", metrics, err)
	}
	assertWebFunction(t, metrics.functions[0], "", "traverse", "", Range{1, 1, 8, 2}, 8, 2, 10, 3, 0)
}

func TestStaticTypeScriptStructure(t *testing.T) {
	source := &review.SourceSnapshot{Content: `function nested(a: boolean, b: boolean, c: boolean) {
  if (a) { if (b) { if (c) return 1; } }
}
function flat(a: boolean, b: boolean, c: boolean) {
  if (!a) return;
  if (!b) return;
  if (!c) return;
}
function render(this: Box, { value }: Item, rows: Item[]) {
  var rows;
  let other = value;
  for (const { value: local } of rows) {
    while (other) { other = other.next; }
  }
  while (value) { break; }
  if (other) { const other = 1; }
  else if (value) { try { use(value); } catch ([first, second]) { use(first); } }
  else { const work = () => { let hidden; return value ? one() : two(); }; }
  const shown = <Pane show={value && other ? value : other} />;
  switch (other) {
    case 1:
    default: return shown;
  }
  return this.ready?.().map(side().inner()).finish();
}
`}
	metrics, err := parseTypeScriptMetrics(t.Context(), source, ".tsx")
	if err != nil || !metrics.complete || len(metrics.functions) != 4 {
		t.Fatalf("unexpected TypeScript structure: %+v, %v", metrics, err)
	}
	assertWebStructure(t, metrics.functions[0], 6, 0, 0, 0, 0)
	assertWebStructure(t, metrics.functions[1], 3, 0, 0, 0, 0)
	assertWebStructure(t, metrics.functions[2], 12, 2, 7, 1, 3)
	assertWebStructure(t, metrics.functions[3], 1, 0, 1, 0, 1)
}

func TestStaticTypeScriptMethodIdentities(t *testing.T) {
	source := &review.SourceSnapshot{Content: `class Box {
  run(a: 'x  y') { return a; }
  static run(a: 'x y') { return a; }
  get key() { return 0; }
  set key(value: number) { use(value); }
  handler = <T>(value: T) => value;
}
const controller = { work(value: number) { return value; } };
`}
	result, err := parseTypeScriptMetrics(t.Context(), source, ".ts")
	if err != nil || !result.complete || len(result.functions) != 6 {
		t.Fatalf("unexpected TypeScript method summaries: %+v, %v", result, err)
	}
	for i, function := range result.functions {
		wantOwner := "Box"
		if i == 5 {
			wantOwner = "controller"
		}
		if function.owner != wantOwner {
			t.Fatalf("declaration %q has owner %q, want %q", function.name, function.owner, wantOwner)
		}
	}
	if result.functions[0].name != "run" || result.functions[1].name != "run" || result.functions[0].signature == result.functions[1].signature ||
		result.functions[2].name != "key" || result.functions[3].name != "key" || result.functions[2].signature == result.functions[3].signature {
		t.Fatalf("function signatures did not distinguish method kinds: %+v", result.functions)
	}
	changed := &review.SourceSnapshot{Content: "class Box { run(renamed: 'x  y') { return renamed; } }\n"}
	other, err := parseTypeScriptMetrics(t.Context(), changed, ".ts")
	if err != nil || !other.complete || len(other.functions) != 1 || other.functions[0].signature != result.functions[0].signature {
		t.Fatalf("renaming a parameter changed its method signature: %+v, %v", other, err)
	}
	changed.Content = "class Box { run(renamed: 'x y') { return renamed; } }\n"
	other, err = parseTypeScriptMetrics(t.Context(), changed, ".ts")
	if err != nil || !other.complete || len(other.functions) != 1 || other.functions[0].signature == result.functions[0].signature {
		t.Fatalf("changing a literal type did not change its signature: %+v, %v", other, err)
	}
}
