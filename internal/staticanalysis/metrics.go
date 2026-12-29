package staticanalysis

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/scanner"
	"go/token"
	"hash"
	"io"
	"slices"
	"strconv"
	"strings"
)

type goFlow struct {
	complexity, nesting, booleanOperators int
}

func measureGoFlow(ctx context.Context, body *ast.BlockStmt) (goFlow, error) {
	type frame struct {
		node                         ast.Node
		depth, expression, operators int
	}
	flow := goFlow{complexity: 1}
	stack := []frame{{expression: -1}}
	ast.Inspect(body, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		if _, nestedFunction := node.(*ast.FuncLit); nestedFunction {
			return false
		}
		parent := stack[len(stack)-1]
		current := frame{node: node, depth: parent.depth, expression: -1}
		if _, expression := node.(ast.Expr); expression {
			current.expression = parent.expression
			switch container := parent.node.(type) {
			case *ast.CallExpr:
				if container.Fun != node {
					current.expression = -1
				}
			case *ast.IndexExpr:
				if container.Index == node {
					current.expression = -1
				}
			case *ast.CompositeLit, *ast.KeyValueExpr:
				// Evaluating each element, key, or value does not extend its sibling's condition.
				current.expression = -1
			}
			if current.expression < 0 {
				current.expression = len(stack)
			}
		}
		switch value := node.(type) {
		case *ast.IfStmt:
			flow.complexity++
			enclosing, elseIf := parent.node.(*ast.IfStmt)
			if !elseIf || enclosing.Else != node {
				current.depth++
			}
		case *ast.ForStmt, *ast.RangeStmt:
			flow.complexity++
			current.depth++
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			current.depth++
		case *ast.CaseClause:
			if value.List != nil {
				flow.complexity++
			}
		case *ast.CommClause:
			if value.Comm != nil {
				flow.complexity++
			}
		}
		flow.nesting = max(flow.nesting, current.depth)
		stack = append(stack, current)
		if binary, ok := node.(*ast.BinaryExpr); ok && (binary.Op == token.LAND || binary.Op == token.LOR) {
			flow.complexity++
			root := &stack[current.expression]
			root.operators++
			flow.booleanOperators = max(flow.booleanOperators, root.operators)
		}
		return true
	})
	return flow, ctx.Err()
}

func goParameterCount(fields *ast.FieldList) int {
	if fields == nil {
		return 0
	}
	count := 0
	for _, field := range fields.List {
		count += max(len(field.Names), 1)
	}
	return count
}

type goSignatureField struct {
	count    int
	identity string
}

func goSignature(sections [3][]goSignatureField) string {
	var signature strings.Builder
	for _, fields := range sections {
		signature.WriteByte('(')
		for i := 0; i < len(fields); {
			identity, count := fields[i].identity, 0
			// Grouped names and consecutive declarations of the same type have the same signature.
			for i < len(fields) && fields[i].identity == identity {
				count += fields[i].count
				i++
			}
			signature.WriteString(strconv.Itoa(count))
			signature.WriteByte(':')
			signature.WriteString(identity)
			signature.WriteByte(';')
		}
		signature.WriteByte(')')
	}
	return signature.String()
}

type metricHashSpan struct {
	start, end int
	result     *string
}

type metricSpanDigest struct {
	span   metricHashSpan
	digest hash.Hash
}

type metricSpanHashes struct {
	pending []metricHashSpan
	open    []metricSpanDigest
	nested  string
}

func goSpan(file *token.File, node ast.Node, result *string) metricHashSpan {
	return metricHashSpan{file.Offset(node.Pos()), file.Offset(node.End()), result}
}

func (hashes *metricSpanHashes) sort() {
	slices.SortFunc(hashes.pending, func(a, b metricHashSpan) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
}

func (hashes *metricSpanHashes) closeAt(offset int) {
	for len(hashes.open) > 0 && hashes.open[len(hashes.open)-1].span.end <= offset {
		last := hashes.open[len(hashes.open)-1]
		hashes.open = hashes.open[:len(hashes.open)-1]
		identity := hex.EncodeToString(last.digest.Sum(nil))
		*last.span.result = identity
		if len(hashes.open) > 0 {
			// Folding a nested identity avoids hashing its tokens again for every enclosing span.
			writeMetricHashToken(hashes.open[len(hashes.open)-1].digest, hashes.nested, identity)
		}
	}
}

func (hashes *metricSpanHashes) writeAt(offset int, kind, literal string, semicolons int) {
	if len(hashes.open) > 0 {
		for range semicolons {
			writeMetricHashToken(hashes.open[len(hashes.open)-1].digest, ";", "")
		}
	}
	for len(hashes.pending) > 0 && hashes.pending[0].start == offset {
		hashes.open = append(hashes.open, metricSpanDigest{hashes.pending[0], sha256.New()})
		hashes.pending = hashes.pending[1:]
	}
	if len(hashes.open) > 0 {
		writeMetricHashToken(hashes.open[len(hashes.open)-1].digest, kind, literal)
	}
}

func scanGoMetrics(ctx context.Context, source string, physical *token.File, sites []goMetricSite) ([]int, error) {
	bodies := metricSpanHashes{pending: make([]metricHashSpan, len(sites)), nested: "nested body"}
	types := metricSpanHashes{nested: "nested type"}
	for i := range sites {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		site := &sites[i]
		bodies.pending[i] = goSpan(physical, site.body, &site.fingerprint)
		for section, fields := range [3]*ast.FieldList{site.typ.TypeParams, site.typ.Params, site.typ.Results} {
			if fields == nil {
				continue
			}
			entries := make([]goSignatureField, len(fields.List))
			for j, field := range fields.List {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				entries[j].count = max(len(field.Names), 1)
				types.pending = append(types.pending, goSpan(physical, field.Type, &entries[j].identity))
			}
			site.signatureFields[section] = entries
		}
	}
	bodies.sort()
	types.sort()
	file := token.NewFileSet().AddFile(physical.Name(), -1, len(source))
	var lexer scanner.Scanner
	lexer.Init(file, []byte(source), nil, 0)
	var lines []int
	lastOffset, physicalLine, semicolons := 0, 1, 0
	for ctx.Err() == nil {
		pos, kind, literal := lexer.Scan()
		offset := file.Offset(pos)
		bodies.closeAt(offset)
		types.closeAt(offset)
		if kind == token.EOF {
			break
		}
		physicalLine += strings.Count(source[lastOffset:offset], "\n")
		lastOffset = offset
		if kind != token.SEMICOLON || literal != "\n" {
			lines = markGoCodeLines(lines, physicalLine, kind, literal)
		}
		if kind == token.SEMICOLON {
			semicolons++
			continue
		}
		// The last separator before a closing brace or parenthesis can be omitted in Go.
		if semicolons > 0 && (kind == token.RBRACE || kind == token.RPAREN) {
			semicolons--
		}
		kindName := kind.String()
		bodies.writeAt(offset, kindName, literal, semicolons)
		types.writeAt(offset, kindName, literal, semicolons)
		semicolons = 0
	}
	return lines, ctx.Err()
}

func markGoCodeLines(lines []int, line int, kind token.Token, literal string) []int {
	if kind != token.STRING || !strings.Contains(literal, "\n") {
		return markCodeLine(lines, line)
	}
	// A raw literal contributes its nonblank physical lines, including text that looks like comments.
	for fragment := range strings.SplitSeq(literal, "\n") {
		if strings.TrimSpace(fragment) != "" {
			lines = markCodeLine(lines, line)
		}
		line++
	}
	return lines
}

func markCodeLine(lines []int, line int) []int {
	if len(lines) == 0 || lines[len(lines)-1] < line {
		return append(lines, line)
	}
	return lines
}

func writeMetricHashToken(digest hash.Hash, kind, literal string) {
	_, _ = io.WriteString(digest, kind)
	_, _ = io.WriteString(digest, "\x00")
	_, _ = io.WriteString(digest, literal)
	_, _ = io.WriteString(digest, "\x00")
}
