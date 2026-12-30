package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/xo/transit"
	"github.com/xo/transit/grammars/csharp"
	"github.com/xo/transit/grammars/java"
)

func collect(node transit.Node, nodes map[string][]transit.Node) {
	nodes[node.Kind()] = append(nodes[node.Kind()], node)
	for child := range node.NamedChildren() {
		collect(child, nodes)
	}
}

func setup(t testing.TB, language *transit.Language) *transit.Parser {
	t.Helper()
	parser := transit.NewParser()
	if err := parser.SetLanguage(language); err != nil {
		t.Fatal(err)
	}
	return parser
}

func TestSamples(t *testing.T) {
	for _, s := range samples {
		if s.name == "csharp" {
			continue
		}
		t.Run(s.name, func(t *testing.T) {
			p := setup(t, s.lang())
			tree, err := p.Parse(t.Context(), []byte(s.valid), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tree.Close()
			root := tree.RootNode()
			if root.HasError() {
				t.Fatal(root)
			}
			nodes := map[string][]transit.Node{}
			collect(root, nodes)
			for kind, prefix := range s.want {
				var found bool
				for _, node := range nodes[kind] {
					start, end := node.StartByte(), node.EndByte()
					if end <= start || end > len(s.valid) ||
						node.StartPoint().Row != strings.Count(s.valid[:start], "\n") ||
						node.EndPoint().Row != strings.Count(s.valid[:end], "\n") {
						t.Fatalf("%s: invalid byte or line range %v", kind, node.Range())
					}
					if strings.HasPrefix(s.valid[start:end], prefix) {
						found = true
						t.Logf("%s bytes [%d:%d] lines %d-%d", kind, start, end,
							node.StartPoint().Row+1, node.EndPoint().Row+1)
					}
				}
				if !found {
					t.Errorf("missing %s %q in %s", kind, prefix, root)
				}
			}
			if count := len(nodes["if_statement"]) + len(nodes["if_expression"]); count != 1 {
				t.Errorf("found %d if nodes, want one", count)
			}
			broken, err := p.Parse(t.Context(), []byte(s.broken), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer broken.Close()
			nodes = map[string][]transit.Node{}
			collect(broken.RootNode(), nodes)
			if !broken.RootNode().HasError() {
				t.Fatal("malformed source was accepted")
			}
			for _, n := range nodes[s.recoveryKind] {
				if strings.Contains(strings.ToLower(n.Text([]byte(s.broken))), "recovered") && !n.HasError() {
					return
				}
			}
			t.Errorf("well-formed declaration after error was lost: %s", broken.RootNode())
		})
	}
}

func TestCancellation(t *testing.T) {
	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			input := bytes.Repeat([]byte(s.valid), 10000)
			for _, c := range []struct {
				name  string
				start func() (context.Context, context.CancelFunc)
				want  error
			}{
				{"cancelled", func() (context.Context, context.CancelFunc) {
					ctx, cancel := context.WithCancel(t.Context())
					cancel()
					return ctx, cancel
				}, context.Canceled},
				{"deadline", func() (context.Context, context.CancelFunc) {
					return context.WithTimeout(t.Context(), time.Millisecond)
				}, context.DeadlineExceeded},
			} {
				p := setup(t, s.lang())
				ctx, cancel := c.start()
				start := time.Now()
				tree, err := p.Parse(ctx, input, nil)
				cancel()
				if tree != nil {
					tree.Close()
				}
				if !errors.Is(err, c.want) {
					t.Errorf("%s: expected %v, got %v", c.name, c.want, err)
				}
				t.Logf("%s: %v, %s", c.name, err, time.Since(start))
				p.Reset()
			}
		})
	}
}

func TestKnownGaps(t *testing.T) {
	for _, c := range []struct {
		name          string
		language      func() *transit.Language
		source        string
		kind          string
		wantError     bool
		wantCount     int
		wantCondition string
	}{
		{"java_unicode_comment", java.Language, "class A { boolean f(boolean yes) {\n // example \u005cu000a if (yes) return true;\n return false;\n} }\n", "if_statement", false, 0, ""},
		{"csharp_basics", csharp.Language, samples[5].valid, "method_declaration", false, 0, ""},
		{"csharp_malformed", csharp.Language, samples[5].broken, "method_declaration", false, 0, ""},
		{"csharp_relational", csharp.Language, "class A { int F(int number) { return number is > 0 ? 1 : 2; } }", "conditional_expression", false, 0, ""},
		{"csx_directive", csharp.Language, "#r \"System.Xml\"\n#load \"example.csx\"\nint Local() => 1;\n", "local_function_statement", false, 0, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := setup(t, c.language())
			tree, err := p.Parse(t.Context(), []byte(c.source), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tree.Close()
			root := tree.RootNode()
			nodes := map[string][]transit.Node{}
			collect(root, nodes)
			t.Logf("errors=%t, %s", root.HasError(), root)
			if root.HasError() != c.wantError || len(nodes[c.kind]) != c.wantCount {
				t.Fatalf("got a different outcome for known gap %s", c.name)
			}
			if c.wantCondition != "" {
				condition, ok := nodes[c.kind][0].ChildByFieldName("condition")
				if !ok || condition.Text([]byte(c.source)) != c.wantCondition {
					t.Fatalf("condition is %q, want %q", condition.Text([]byte(c.source)), c.wantCondition)
				}
			}
		})
	}
}

func BenchmarkParse(b *testing.B) {
	for _, s := range samples {
		b.Run(s.name, func(b *testing.B) {
			p := setup(b, s.lang())
			input := []byte(s.valid)
			b.SetBytes(int64(len(input)))
			b.ReportAllocs()
			for b.Loop() {
				tree, err := p.Parse(b.Context(), input, nil)
				if err != nil || tree.RootNode().HasError() {
					b.Fatalf("parse error: %v", err)
				}
				tree.Close()
			}
		})
	}
}
