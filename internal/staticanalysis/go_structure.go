package staticanalysis

import (
	"go/ast"
	"go/token"
)

type goLocalScope struct {
	names map[string]token.Pos
	outer *goLocalScope
}

func (s *goLocalScope) declare(identifier *ast.Ident, visibleFrom token.Pos) int {
	if identifier == nil || identifier.Name == "_" {
		return 0
	}
	if _, declared := s.names[identifier.Name]; declared {
		return 0
	}
	if s.names == nil {
		s.names = map[string]token.Pos{}
	}
	s.names[identifier.Name] = visibleFrom
	return 1
}

func (s *goLocalScope) shadows(identifier *ast.Ident) bool {
	for scope := s; scope != nil; scope = scope.outer {
		if from, declared := scope.names[identifier.Name]; declared && from <= identifier.Pos() {
			return true
		}
	}
	return false
}

func (s *goLocalScope) includeFields(fields *ast.FieldList) {
	if fields != nil {
		for _, field := range fields.List {
			for _, name := range field.Names {
				s.declare(name, token.NoPos)
			}
		}
	}
}

func (f *goFlowFrame) enterGoLocals(parent ast.Node) int {
	switch node := f.node.(type) {
	case *ast.BlockStmt:
		if parent != nil {
			f.locals = &goLocalScope{outer: f.locals}
		}
	case *ast.IfStmt, *ast.ForStmt, *ast.CommClause:
		f.locals = &goLocalScope{outer: f.locals}
	case *ast.SwitchStmt, *ast.SelectStmt:
		f.locals, f.typeSwitchName = &goLocalScope{outer: f.locals}, ""
	case *ast.TypeSwitchStmt:
		f.locals, f.typeSwitchName = &goLocalScope{outer: f.locals}, ""
		if assigned, ok := node.Assign.(*ast.AssignStmt); ok && len(assigned.Lhs) == 1 && assigned.Tok == token.DEFINE {
			if name, ok := assigned.Lhs[0].(*ast.Ident); ok && name.Name != "_" {
				f.typeSwitchName = name.Name
			}
		}
	case *ast.CaseClause:
		f.locals = &goLocalScope{outer: f.locals}
		if f.typeSwitchName != "" {
			f.locals.names = map[string]token.Pos{f.typeSwitchName: node.Colon}
			f.typeSwitchName = ""
		}
	case *ast.RangeStmt:
		f.locals = &goLocalScope{outer: f.locals}
		if node.Tok == token.DEFINE {
			key, _ := node.Key.(*ast.Ident)
			value, _ := node.Value.(*ast.Ident)
			return f.locals.declare(key, node.Body.Pos()) + f.locals.declare(value, node.Body.Pos())
		}
	case *ast.ValueSpec:
		if declaration, ok := parent.(*ast.GenDecl); ok && (declaration.Tok == token.VAR || declaration.Tok == token.CONST) {
			count := 0
			for _, name := range node.Names {
				count += f.locals.declare(name, node.End())
			}
			if declaration.Tok == token.VAR {
				return count
			}
		}
	case *ast.AssignStmt:
		if node.Tok != token.DEFINE {
			return 0
		}
		if enclosing, ok := parent.(*ast.TypeSwitchStmt); ok && enclosing.Assign == node && f.typeSwitchName != "" {
			// The single syntactic binding is in each case scope, outside the switch initializer.
			return 1
		}
		count := 0
		for _, target := range node.Lhs {
			name, _ := target.(*ast.Ident)
			count += f.locals.declare(name, node.End())
		}
		return count
	}
	return 0
}

func goSwitchCases(body *ast.BlockStmt) int {
	count := len(body.List)
	for i, statement := range body.List {
		switch clause := statement.(type) {
		case *ast.CaseClause:
			if clause.List == nil && !goCaseHasBody(clause.Body) {
				count--
			} else if i+1 < len(body.List) && len(clause.Body) == 1 {
				if branch, ok := clause.Body[0].(*ast.BranchStmt); ok && branch.Tok == token.FALLTHROUGH {
					count--
				}
			}
		case *ast.CommClause:
			if clause.Comm == nil && !goCaseHasBody(clause.Body) {
				count--
			}
		}
	}
	return count
}

func goCaseHasBody(statements []ast.Stmt) bool {
	for _, statement := range statements {
		if _, empty := statement.(*ast.EmptyStmt); !empty {
			return true
		}
	}
	return false
}

func goFileTypes(file *ast.File) map[string]bool {
	types := map[string]bool{}
	for _, declaration := range file.Decls {
		group, ok := declaration.(*ast.GenDecl)
		if !ok || group.Tok != token.TYPE {
			continue
		}
		for _, spec := range group.Specs {
			if definition, ok := spec.(*ast.TypeSpec); ok {
				types[definition.Name.Name] = true
			}
		}
	}
	return types
}

func goConversionTarget(expression ast.Expr, packageTypes map[string]bool, locals *goLocalScope) bool {
	for {
		switch target := ast.Unparen(expression).(type) {
		case *ast.ArrayType, *ast.MapType, *ast.StructType, *ast.InterfaceType, *ast.FuncType, *ast.ChanType:
			return true
		case *ast.Ident:
			return packageTypes[target.Name] && !locals.shadows(target)
		case *ast.StarExpr:
			expression = target.X
		case *ast.IndexExpr:
			expression = target.X
		case *ast.IndexListExpr:
			expression = target.X
		default:
			return false
		}
	}
}

func goCallChain(node ast.Node, depths map[ast.Expr]int, packageTypes map[string]bool, locals *goLocalScope) int {
	expression, ok := node.(ast.Expr)
	if !ok {
		return 0
	}
	var depth int
	switch child := expression.(type) {
	case *ast.CallExpr:
		if goConversionTarget(child.Fun, packageTypes, locals) {
			if len(child.Args) == 1 {
				depth = depths[child.Args[0]]
			}
		} else {
			depth = 1 + depths[child.Fun]
		}
	case *ast.SelectorExpr:
		depth = depths[child.X]
	case *ast.IndexExpr:
		depth = depths[child.X]
	case *ast.IndexListExpr:
		depth = depths[child.X]
	case *ast.ParenExpr:
		depth = depths[child.X]
	case *ast.StarExpr:
		depth = depths[child.X]
	case *ast.TypeAssertExpr:
		depth = depths[child.X]
	}
	if depth > 0 {
		depths[expression] = depth
	}
	return depth
}
