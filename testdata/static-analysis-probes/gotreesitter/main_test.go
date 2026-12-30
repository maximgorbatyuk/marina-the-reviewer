package probe

import (
	"bytes"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
	"testing"

	sitter "github.com/odvcencio/gotreesitter"
	"github.com/odvcencio/gotreesitter/grammars/javascript"
	"github.com/odvcencio/gotreesitter/grammars/rust"
	"github.com/odvcencio/gotreesitter/grammars/tsx"
	"github.com/odvcencio/gotreesitter/grammars/typescript"
)

type sample struct {
	name                    string
	lang                    func() *sitter.Language
	source, broken, recover string
	want                    map[string]string
}

var samples = []sample{
	{
		"rust", rust.Language,
		"trait Example { fn declared(&self); }\nstruct Demo;\nimpl Demo {\n    fn run(&self, input: Option<i32>) -> Option<i32> {\n        // if else match\n        let note = r#\"if match\"#;\n        let f = |x| if x > 0 { x } else { 0 };\n        'outer: loop { break 'outer; }\n        match input? { n if n > 0 => Some(f(n)), _ => None }\n    }\n}\n",
		"fn bad() { let v = ; }\nfn recovered() {}\n", "function_item",
		map[string]string{"function_signature_item": "fn declared(&self);", "function_item": "fn run(", "if_expression": "if x > 0", "closure_expression": "|x| if x > 0", "loop_expression": "'outer: loop", "match_expression": "match input?", "try_expression": "input?", "raw_string_literal": "r#\"if match\"#"},
	},
	{
		"javascript", javascript.Language,
		"export class Row {\n  run({ x }) {\n    // if else\n    const text = `if ${x}`;\n    const f = (n) => { if (n > 0) return n; return 0; };\n    return <Pane value={f(x)} />;\n  }\n}\n",
		"function broken() { const wrong = ; }\nfunction recovered() {}\n", "function_declaration",
		map[string]string{"method_definition": "run({ x })", "object_pattern": "{ x }", "if_statement": "if (n > 0)", "arrow_function": "(n) =>", "jsx_self_closing_element": "<Pane", "template_string": "`if"},
	},
	{
		"typescript", typescript.Language,
		"import type { Input } from './input';\nexport function load(n: number): number;\nexport function load(n: number): number {\n  // if else\n  const text = 'if else';\n  const f = <T>(entry: T) => ({entry});\n  if (n > 0) return f(n).entry;\n  return f?.(n).entry;\n}\n",
		"function broken() { const wrong = ; }\nfunction recovered(): void {}\n", "function_declaration",
		map[string]string{"import_statement": "import type", "function_signature": "function load(", "function_declaration": "function load(", "if_statement": "if (n > 0)", "arrow_function": "<T>(entry: T)", "call_expression": "f?.(n)"},
	},
	{
		"tsx", tsx.Language,
		"export const render = <T,>(value: T) => {\n  // if JSX is parsed as markup\n  if (value) return <Pane value={value} />;\n  return null;\n};\n",
		"const broken = ;\nconst recovered = () => <Pane />;\n", "arrow_function",
		map[string]string{"arrow_function": "<T,>(value: T)", "if_statement": "if (value)", "jsx_self_closing_element": "<Pane"},
	},
}

func collect(node *sitter.Node, lang *sitter.Language, nodes map[string][]*sitter.Node) {
	kind := node.Type(lang)
	nodes[kind] = append(nodes[kind], node)
	for i := range node.NamedChildCount() {
		collect(node.NamedChild(i), lang, nodes)
	}
}

func TestSyntaxSamples(t *testing.T) {
	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			language := s.lang()
			p := sitter.NewParser(language)
			tree, err := p.Parse([]byte(s.source))
			if err != nil {
				t.Fatal(err)
			}
			defer tree.Release()
			root := tree.RootNode()
			if root.HasError() {
				t.Fatal(root.SExpr(language))
			}
			nodes := map[string][]*sitter.Node{}
			collect(root, language, nodes)
			for kind, prefix := range s.want {
				var found bool
				for _, node := range nodes[kind] {
					start, end := node.StartByte(), node.EndByte()
					if end <= start || int(end) > len(s.source) ||
						int(node.StartPoint().Row) != strings.Count(s.source[:start], "\n") {
						t.Fatalf("%s: invalid range %d-%d, row %v", kind, start, end, node.StartPoint())
					}
					if strings.HasPrefix(s.source[start:end], prefix) {
						found = true
						t.Logf("%s [%d:%d] rows %d-%d %q", kind, start, end,
							node.StartPoint().Row+1, node.EndPoint().Row+1, prefix)
					}
				}
				if !found {
					t.Errorf("missing %s %s in %s", kind, prefix, root.SExpr(language))
				}
			}
			if ifCount := len(nodes["if_statement"]) + len(nodes["if_expression"]); ifCount != 1 {
				t.Errorf("found %d if nodes, want one", ifCount)
			}
			recovered, err := p.Parse([]byte(s.broken))
			if err != nil {
				t.Fatal(err)
			}
			defer recovered.Release()
			root = recovered.RootNode()
			nodes = map[string][]*sitter.Node{}
			collect(root, language, nodes)
			if !root.HasError() {
				t.Fatal("malformed source was accepted")
			}
			for _, n := range nodes[s.recover] {
				if n.StartPoint().Row == 1 && !n.HasError() {
					return
				}
			}
			t.Errorf("well-formed declaration after the error was lost: %s", root.SExpr(language))
		})
	}
}

func TestResourceStop(t *testing.T) {
	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			input := bytes.Repeat([]byte(s.source), 1000)
			flags := []struct {
				name  string
				setup func(*sitter.Parser)
			}{
				{"cancel", func(p *sitter.Parser) { value := uint32(1); p.SetCancellationFlag(&value) }},
				{"timeout", func(p *sitter.Parser) { p.SetTimeoutMicros(1) }},
				{"memory", func(p *sitter.Parser) { p.SetMemoryBudgetBytes(1024) }},
			}
			for _, f := range flags {
				p := sitter.NewParser(s.lang())
				f.setup(p)
				tree, err := p.ParseStrict(input)
				if tree != nil {
					tree.Release()
				}
				var stopped *sitter.ParseStoppedEarlyError
				if !errors.As(err, &stopped) {
					t.Errorf("%s on %d bytes: %T %v", f.name, len(input), err, err)
				} else {
					t.Logf("%s: %v", f.name, stopped)
				}
			}
		})
	}
}

func TestGoPhysicalPositions(t *testing.T) {
	const good = "package demo\n//line alternate.go:100\nfunc run(x, y int) int {\n  _ = \"if else\"\n  f := func(n int) int { if n > 0 { return n }; return 0 }\n  if x == y { return 0 }\n  return f(y)\n}\n"
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, "sample.go", good, parser.ParseComments|parser.SkipObjectResolution|parser.AllErrors)
	if err != nil {
		t.Fatal(err)
	}
	f := parsed.Decls[0].(*ast.FuncDecl)
	if fset.PositionFor(f.Pos(), false).Line != 3 || fset.Position(f.Pos()).Line != 100 ||
		len(f.Type.Params.List[0].Names) != 2 || fset.PositionFor(f.End(), false).Line != 8 {
		t.Fatal("physical range or grouped parameters lost")
	}
	var ifs, closures int
	ast.Inspect(f.Body, func(n ast.Node) bool {
		switch n.(type) {
		case *ast.IfStmt:
			ifs++
		case *ast.FuncLit:
			closures++
			return false
		}
		return true
	})
	if ifs != 1 || closures != 1 {
		t.Fatalf("outer flow: %d conditions, %d closures", ifs, closures)
	}
	parsed, err = parser.ParseFile(token.NewFileSet(), "sample.go", "package demo\nfunc bad() { var = 1 }\nfunc recovered() {}\n", parser.AllErrors)
	if err == nil || parsed == nil || len(parsed.Decls) != 2 || parsed.Decls[1].(*ast.FuncDecl).Name.Name != "recovered" {
		t.Fatalf("syntax error or follow-on declaration was lost: %#v / %v", parsed, err)
	}
}

func BenchmarkSyntax(b *testing.B) {
	for _, s := range samples {
		b.Run(s.name, func(b *testing.B) {
			input := []byte(s.source)
			p := sitter.NewParser(s.lang())
			b.SetBytes(int64(len(input)))
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				tree, err := p.Parse(input)
				if err != nil || tree.RootNode().HasError() {
					b.Fatal(err)
				}
				tree.Release()
			}
		})
	}
	b.Run("go", func(b *testing.B) {
		const input = "package demo\nfunc run(x int) int { if x == 0 { return 1 }; return x }\n"
		b.SetBytes(int64(len(input)))
		for range b.N {
			_, err := parser.ParseFile(token.NewFileSet(), "example.go", input, parser.ParseComments|parser.SkipObjectResolution|parser.AllErrors)
			if err != nil {
				b.Fatal(err)
			}
		}
	})
}
