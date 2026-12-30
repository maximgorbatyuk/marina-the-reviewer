package main

import (
	"context"
	"fmt"
	"os"

	"github.com/xo/transit"
	"github.com/xo/transit/grammars/csharp"
	"github.com/xo/transit/grammars/java"
	"github.com/xo/transit/grammars/javascript"
	"github.com/xo/transit/grammars/rust"
	"github.com/xo/transit/grammars/typescript/tsx"
	"github.com/xo/transit/grammars/typescript/typescript"
)

type sample struct {
	name         string
	lang         func() *transit.Language
	valid        string
	broken       string
	want         map[string]string
	recoveryKind string
}

var samples = []sample{
	{
		"rust", rust.Language,
		"trait Example { fn declared(&self); }\nstruct Demo;\nimpl Demo {\n    fn run(&self, input: Option<i32>) -> Option<i32> {\n        // if else match\n        let note = r#\"if match\"#;\n        let f = |x| if x > 0 { x } else { 0 };\n        'outer: loop { break 'outer; }\n        match input? { n if n > 0 => Some(f(n)), _ => None }\n    }\n}\n",
		"fn bad() { let v = ; }\nfn recovered() {}\n",
		map[string]string{"function_signature_item": "fn declared(&self);", "function_item": "fn run(", "if_expression": "if x > 0", "closure_expression": "|x| if x > 0", "loop_expression": "'outer: loop", "match_expression": "match input?", "try_expression": "input?", "raw_string_literal": "r#\"if match\"#"},
		"function_item",
	},
	{
		"javascript", javascript.Language,
		"export class Row {\n  run({ x }) {\n    // if else\n    const text = \x60if \x24{x}\x60;\n    const f = (n) => { if (n > 0) return n; return 0; };\n    return <Pane value={f(x)} />;\n  }\n}\n",
		"function broken() { const wrong = ; }\nfunction recovered() {}\n",
		map[string]string{"method_definition": "run({ x })", "object_pattern": "{ x }", "if_statement": "if (n > 0)", "arrow_function": "(n) =>", "jsx_self_closing_element": "<Pane", "template_string": "\x60if"},
		"function_declaration",
	},
	{
		"typescript", typescript.Language,
		"import type { Input } from './input';\nexport function load(n: number): number;\nexport function load(n: number): number {\n  // if else\n  const text = 'if else';\n  const f = <T>(entry: T) => ({entry});\n  if (n > 0) return f(n).entry;\n  return f?.(n).entry;\n}\n",
		"function broken(): void { const wrong = ; }\nfunction recovered(): void {}\n",
		map[string]string{"import_statement": "import type", "function_signature": "function load(", "function_declaration": "function load(", "if_statement": "if (n > 0)", "arrow_function": "<T>(entry: T)", "call_expression": "f?.(n)"},
		"function_declaration",
	},
	{
		"tsx", tsx.Language,
		"export const render = <T,>(value: T) => {\n  // if JSX is parsed as markup\n  if (value) return <Pane value={value} />;\n  return null;\n};\n",
		"const broken = ;\nconst recovered = () => <Pane />;\n",
		map[string]string{"arrow_function": "<T,>(value: T)", "if_statement": "if (value)", "jsx_self_closing_element": "<Pane"},
		"lexical_declaration",
	},
	{
		"java", java.Language,
		"class Ledger {\n  private long amount;\n  Ledger(long amount) { this.amount = amount; }\n  boolean covers(long cost) {\n    // if else\n    String note = \"if else\";\n    if (cost < 0) return false;\n    return cost <= amount;\n  }\n}\n",
		"class Ledger {\n  void broken() { int x = ; }\n  void recovered() {}\n}\n",
		map[string]string{"constructor_declaration": "Ledger(long amount)", "method_declaration": "boolean covers(", "if_statement": "if (cost < 0)"},
		"method_declaration",
	},
	{
		"csharp", csharp.Language,
		"partial class Meter {\n  public int Count { get; set; }\n  public Meter(int count) { Count = count; }\n  public bool Ready(int minimum) {\n    // if else\n    var text = $\"if {Count}\";\n    if (Count >= minimum) return true;\n    return false;\n  }\n}\n",
		"class Meter {\n  void Broken() { int x = ; }\n  void Recovered() {}\n}\n",
		map[string]string{"property_declaration": "public int Count", "constructor_declaration": "public Meter(int count)", "method_declaration": "public bool Ready(", "if_statement": "if (Count >= minimum)", "interpolated_string_expression": "\x24\"if"},
		"method_declaration",
	},
}

func main() {
	for _, s := range samples {
		parser := transit.NewParser()
		if err := parser.SetLanguage(s.lang()); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		tree, err := parser.Parse(context.Background(), []byte(s.valid), nil)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(s.name, tree.RootNode())
		tree.Close()
	}
}
