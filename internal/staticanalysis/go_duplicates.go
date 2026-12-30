package staticanalysis

import (
	"context"
	"go/ast"
	"go/token"
	"sort"
	"strconv"
	"strings"
)

func goDuplicateBoundaries(ctx context.Context, file *ast.File, physical *token.File, tokens []metricToken) map[int]bool {
	boundaries := map[int]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		if ctx.Err() != nil {
			return false
		}
		switch node.(type) {
		case *ast.EmptyStmt, *ast.BlockStmt:
			return true
		case ast.Stmt, ast.Decl, ast.Spec:
			end := physical.Offset(node.End())
			i := sort.Search(len(tokens), func(i int) bool { return tokens[i].end > end })
			if i > 0 {
				boundaries[tokens[i-1].start] = true
			}
		}
		return true
	})
	return boundaries
}

func goDuplicateLiterals(ctx context.Context, file *ast.File, physical *token.File, source string) ([]duplicateLiteral, string) {
	var literals []duplicateLiteral
	reason := ""
	ast.Inspect(file, func(node ast.Node) bool {
		if ctx.Err() != nil || reason == "duplicate_literal_limit" {
			return false
		}
		switch literal := node.(type) {
		case *ast.ImportSpec:
			return false
		case *ast.BasicLit:
			if literal.Kind != token.STRING {
				return false
			}
			value, err := strconv.Unquote(literal.Value)
			if err != nil {
				reason = "go_string_literal_unverified"
				return false
			}
			if value == "" {
				return false
			}
			start := physical.Offset(literal.Pos())
			end := start + len(literal.Value)
			if end > len(source) {
				reason = "go_string_literal_unverified"
				return false
			}
			if source[start] == '`' {
				// The Go scanner removes carriage returns from raw literal values.
				closing := strings.IndexByte(source[start+1:], '`')
				if closing < 0 {
					reason = "go_string_literal_unverified"
					return false
				}
				end = start + closing + 2
			}
			if len(literals) == maxDuplicateLiteralsPerFile {
				reason = "duplicate_literal_limit"
				return false
			}
			literals = append(literals, duplicateLiteral{span: branchSpan{start: start, end: end}, value: value})
			return false
		}
		return true
	})
	return literals, reason
}
