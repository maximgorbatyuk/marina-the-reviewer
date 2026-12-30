package staticanalysis

import (
	"context"
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type goStyleScope struct {
	executable  bool
	parameters  bool
	declaration token.Token
}

func goStyleEvidence(ctx context.Context, file *ast.File, physical *token.File, source *review.SourceSnapshot, info *types.Info) styleEvidence {
	evidence := styleEvidence{}
	documentation := map[*ast.CommentGroup]bool{file.Doc: true}
	addName := func(ident *ast.Ident, kind styleNameKind) {
		if ident != nil && ident.Name != "_" {
			evidence.addName(styleName{goStyleSpan(physical, ident), ident.Name, kind})
		}
	}
	scopes := []goStyleScope{{}}
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			scopes = scopes[:len(scopes)-1]
			return true
		}
		if ctx.Err() != nil {
			return false
		}
		scope := scopes[len(scopes)-1]
		switch node := node.(type) {
		case *ast.FuncDecl:
			documentation[node.Doc] = true
			if !goExternalStyleName(node, source.Path) {
				addName(node.Name, styleMethodName)
			}
			scope.executable = true
			if node.Recv != nil {
				for _, field := range node.Recv.List {
					for _, name := range field.Names {
						addName(name, styleVariableName)
					}
				}
			}
		case *ast.FuncLit:
			scope.executable = true
		case *ast.FuncType:
			scope.parameters = scope.executable
		case *ast.GenDecl:
			documentation[node.Doc] = true
			scope.declaration = node.Tok
			if node.Tok == token.CONST || node.Tok == token.TYPE {
				scope.executable = false
			}
		case *ast.TypeSpec:
			documentation[node.Doc] = true
			addName(node.Name, styleTypeName)
		case *ast.ValueSpec:
			documentation[node.Doc] = true
			kind := styleVariableName
			if scope.declaration == token.CONST {
				kind = styleConstantName
			}
			for _, name := range node.Names {
				addName(name, kind)
			}
		case *ast.Field:
			documentation[node.Doc] = true
			if scope.parameters {
				for _, name := range node.Names {
					addName(name, styleVariableName)
				}
			}
			scope.parameters = false
			scope.executable = false
		case *ast.ArrayType, *ast.CompositeLit:
			scope.executable = false
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				goStyleBindings(info, &evidence, addName, node.Lhs...)
			}
		case *ast.RangeStmt:
			if node.Tok == token.DEFINE {
				goStyleBindings(info, &evidence, addName, node.Key, node.Value)
			}
		case *ast.UnaryExpr:
			if literal, ok := ast.Unparen(node.X).(*ast.BasicLit); ok && scope.executable && node.Op == token.SUB && goStyleNumeric(literal) {
				evidence.addNumber(styleNumber{goStyleSpan(physical, node), "-" + literal.Value})
				return false
			}
		case *ast.BasicLit:
			if scope.executable && goStyleNumeric(node) {
				evidence.addNumber(styleNumber{goStyleSpan(physical, node), node.Value})
			}
		}
		scopes = append(scopes, scope)
		return true
	})
	for _, group := range file.Comments {
		for _, comment := range group.List {
			if ctx.Err() != nil {
				return evidence
			}
			start := physical.Offset(comment.Slash)
			end := goStyleCommentEnd(source.Content, start)
			evidence.addComment(styleComment{span: branchSpan{start, end}, documentation: documentation[group]})
		}
	}
	return evidence
}

func goStyleBindings(info *types.Info, evidence *styleEvidence, add func(*ast.Ident, styleNameKind), names ...ast.Expr) {
	if info == nil {
		evidence.limit(NamingConvention)
		return
	}
	for _, value := range names {
		if name, ok := value.(*ast.Ident); ok && info.Defs[name] != nil {
			add(name, styleVariableName)
		}
	}
}

func goStyleSpan(physical *token.File, node ast.Node) branchSpan {
	return branchSpan{physical.Offset(node.Pos()), physical.Offset(node.End())}
}

func goStyleNumeric(value *ast.BasicLit) bool {
	return value.Kind == token.INT || value.Kind == token.FLOAT
}

func goExternalStyleName(function *ast.FuncDecl, filename string) bool {
	if function.Name.Name == "main" || function.Name.Name == "init" {
		return true
	}
	if strings.HasSuffix(filename, "_test.go") {
		for _, prefix := range []string{"Test", "Benchmark", "Example", "Fuzz"} {
			if strings.HasPrefix(function.Name.Name, prefix) {
				return true
			}
		}
	}
	if function.Doc != nil {
		for _, comment := range function.Doc.List {
			if strings.HasPrefix(comment.Text, "//go:linkname ") || strings.HasPrefix(comment.Text, "//export ") {
				return true
			}
		}
	}
	return false
}

func goStyleCommentEnd(content string, start int) int {
	if strings.HasPrefix(content[start:], "/*") {
		if end := strings.Index(content[start+2:], "*/"); end >= 0 {
			return start + end + 4
		}
	}
	if end := strings.IndexByte(content[start:], '\n'); end >= 0 {
		end += start
		if end > start && content[end-1] == '\r' {
			end--
		}
		return end
	}
	return len(content)
}
