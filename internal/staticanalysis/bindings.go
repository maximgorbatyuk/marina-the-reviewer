package staticanalysis

import (
	"context"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

type goBindings struct {
	ctx       context.Context
	file      *token.File
	info      *types.Info
	read      map[types.Object]bool
	unknown   map[string]bool
	selectors map[string]bool
	keys      branchBuilder
	scopeKeys map[*types.Scope]string
	callable  *types.Scope
}

func newGoBindings(ctx context.Context, info *types.Info, file *ast.File, physical *token.File, source string, tokens []metricToken) *goBindings {
	bindings := &goBindings{ctx: ctx, file: physical, info: info, read: map[types.Object]bool{}, unknown: map[string]bool{},
		selectors: map[string]bool{}, keys: branchBuilder{ctx: ctx, source: source, tokens: tokens}, scopeKeys: map[*types.Scope]string{}}
	if info == nil {
		return bindings
	}
	writes := map[*ast.Ident]bool{}
	write := func(expression ast.Expr) {
		if identifier, ok := ast.Unparen(expression).(*ast.Ident); ok {
			writes[identifier] = true
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if ctx.Err() != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.IfStmt:
			if key := bindings.keys.key(bindings.span(node.Cond)); key != "" {
				if scope := info.Scopes[node.Body]; scope != nil {
					bindings.scopeKeys[scope] = key + ":then"
				}
				if alternative, ok := node.Else.(*ast.BlockStmt); ok {
					if scope := info.Scopes[alternative]; scope != nil {
						bindings.scopeKeys[scope] = key + ":else"
					}
				}
			}
		case *ast.AssignStmt:
			if node.Tok == token.ASSIGN || node.Tok == token.DEFINE {
				for _, target := range node.Lhs {
					write(target)
				}
			}
		case *ast.RangeStmt:
			write(node.Key)
			write(node.Value)
		case *ast.SelectorExpr:
			if head, ok := node.X.(*ast.Ident); ok {
				object := info.Uses[head]
				if imported, ok := object.(*types.PkgName); object == nil || ok && !imported.Imported().Complete() {
					bindings.selectors[head.Name] = true
				}
			}
		case *ast.Ident:
			if info.Uses[node] == nil && info.Defs[node] == nil && node.Name != "_" {
				bindings.unknown[node.Name] = true
			}
		}
		return true
	})
	for identifier, object := range info.Uses {
		if ctx.Err() != nil {
			break
		}
		if !writes[identifier] {
			bindings.read[object] = true
		}
	}
	return bindings
}

func (b *goBindings) span(node ast.Node) branchSpan {
	return branchSpan{b.file.Offset(node.Pos()), b.file.Offset(node.End())}
}

func (b *goBindings) key(evidence *semanticEvidence, id RuleID, node ast.Node) string {
	key := b.keys.key(b.span(node))
	if key == "" {
		evidence.limitRule(id, "semantic_comparison_limit")
		return ""
	}
	if b.callable != nil {
		key = b.scopeKey(b.callable.Innermost(node.Pos())) + ":" + key
	}
	return key
}

func (b *goBindings) scopeKey(scope *types.Scope) string {
	var path strings.Builder
	for ; scope != nil && scope != b.callable; scope = scope.Parent() {
		if key := b.scopeKeys[scope]; key != "" {
			path.WriteString(key)
			path.WriteByte('/')
		}
	}
	return path.String()
}

func (b *goBindings) imports(file *ast.File, evidence *semanticEvidence) {
	for _, imported := range file.Imports {
		if b.ctx.Err() != nil {
			return
		}
		var binding types.Object
		alias := ""
		if imported.Name != nil {
			alias = imported.Name.Name
			if alias == "_" {
				continue
			}
			if alias == "." {
				evidence.limitRule(UnusedImport, "go_dot_import_unproven")
				continue
			}
		}
		if b.info == nil {
			evidence.limitRule(UnusedImport, "go_import_binding_unavailable")
			continue
		}
		if imported.Name != nil {
			binding = b.info.Defs[imported.Name]
		} else {
			binding = b.info.Implicits[imported]
		}
		if binding != nil && b.read[binding] {
			continue
		}
		if alias == "" && len(b.selectors) != 0 || alias != "" && b.selectors[alias] {
			evidence.limitRule(UnusedImport, "go_import_reference_unproven")
			continue
		}
		path, err := strconv.Unquote(imported.Path.Value)
		if err == nil {
			evidence.record(UnusedImport, b.span(imported), alias+":"+path, "The import has no reference in this file")
		}
	}
}

func (b *goBindings) declared(expression ast.Expr, evidence *semanticEvidence) {
	identifier, ok := expression.(*ast.Ident)
	if !ok || identifier.Name == "_" {
		return
	}
	binding, known := b.info.Defs[identifier].(*types.Var)
	if !known {
		if b.info.Uses[identifier] == nil {
			evidence.limitRule(UnusedVariable, "go_local_binding_unavailable")
		}
		return
	}
	if b.read[binding] {
		return
	}
	if b.unknown[identifier.Name] {
		evidence.limitRule(UnusedVariable, "go_local_reference_unproven")
		return
	}
	evidence.record(UnusedVariable, b.span(identifier), b.scopeKey(binding.Parent())+identifier.Name, "The local variable has no reading reference, including in closures")
}

func (b *goBindings) assignments(node *ast.AssignStmt, evidence *semanticEvidence) {
	if node.Tok == token.DEFINE {
		for _, name := range node.Lhs {
			b.declared(name, evidence)
		}
	}
	if node.Tok != token.ASSIGN || len(node.Lhs) != len(node.Rhs) {
		return
	}
	for i, lhs := range node.Lhs {
		left, ok := ast.Unparen(lhs).(*ast.Ident)
		right, direct := ast.Unparen(node.Rhs[i]).(*ast.Ident)
		if !ok || !direct || left.Name == "_" || left.Name != right.Name {
			continue
		}
		target, variable := b.info.Uses[left].(*types.Var)
		origin := b.info.Uses[right]
		if variable && target == origin {
			if b.previousWriteMayReach(node.Lhs[:i], target) {
				continue
			}
			if key := b.key(evidence, SelfAssignment, node); key != "" {
				evidence.record(SelfAssignment, b.span(left), left.Name+":"+key, "Both sides of the assignment refer to the same variable")
			}
		} else if !variable || origin == nil {
			evidence.limitRule(SelfAssignment, "go_assignment_binding_unproven")
		}
	}
}

func (b *goBindings) previousWriteMayReach(targets []ast.Expr, variable *types.Var) bool {
	for _, target := range targets {
		name, direct := ast.Unparen(target).(*ast.Ident)
		if !direct {
			return true
		}
		if name.Name == "_" {
			continue
		}
		other, known := b.info.Uses[name].(*types.Var)
		if !known || other == variable {
			return true
		}
	}
	return false
}

func (b *goBindings) comparison(node *ast.BinaryExpr, evidence *semanticEvidence) {
	if node.Op != token.EQL && node.Op != token.NEQ {
		return
	}
	for _, operands := range [2][2]ast.Expr{{node.X, node.Y}, {node.Y, node.X}} {
		literal, ok := ast.Unparen(operands[0]).(*ast.Ident)
		if !ok || literal.Name != "true" && literal.Name != "false" {
			continue
		}
		object := b.info.Uses[literal]
		if object != types.Universe.Lookup(literal.Name) {
			if object == nil {
				evidence.limitRule(RedundantBooleanComparison, "go_boolean_constant_unproven")
			}
			continue
		}
		observed := b.info.TypeOf(operands[1])
		if observed == nil {
			evidence.limitRule(RedundantBooleanComparison, "go_boolean_type_unproven")
			continue
		}
		if types.Identical(observed, types.Typ[types.Bool]) {
			if key := b.key(evidence, RedundantBooleanComparison, node); key != "" {
				evidence.recordPredeclared(RedundantBooleanComparison, b.span(node), key, "A value of type bool is compared to a boolean literal", literal.Name)
			}
		}
		return
	}
}

func goPackageNames(ctx context.Context, file *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, statement := range file.Decls {
		if ctx.Err() != nil {
			return names
		}
		switch declaration := statement.(type) {
		case *ast.FuncDecl:
			if declaration.Recv == nil {
				names[declaration.Name.Name] = true
			}
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				switch definition := spec.(type) {
				case *ast.TypeSpec:
					names[definition.Name.Name] = true
				case *ast.ValueSpec:
					for _, name := range definition.Names {
						names[name.Name] = true
					}
				}
			}
		}
	}
	return names
}

func limitShadowedGoNames(ctx context.Context, sources []analyzedSource) {
	shadowed := map[string]map[string]bool{}
	for _, source := range sources {
		if ctx.Err() != nil {
			return
		}
		pkg := path.Dir(source.path) + "#" + source.metrics.packageName
		for _, name := range []string{"panic", "true", "false", "error"} {
			if source.metrics.goNames[name] {
				if shadowed[pkg] == nil {
					shadowed[pkg] = map[string]bool{}
				}
				shadowed[pkg][name] = true
			}
		}
	}
	for i := range sources {
		if ctx.Err() != nil {
			return
		}
		source := &sources[i]
		bindings := shadowed[path.Dir(source.path)+"#"+source.metrics.packageName]
		if len(bindings) == 0 {
			continue
		}
		limit := func(issues []semanticIssue, reasons map[RuleID]string) ([]semanticIssue, map[RuleID]string) {
			unknown := func(issue semanticIssue) bool {
				return bindings[issue.predeclared] || issue.rule == IgnoredError && bindings["error"]
			}
			if !slices.ContainsFunc(issues, unknown) {
				return issues, reasons
			}
			reasons = maps.Clone(reasons)
			if reasons == nil {
				reasons = map[RuleID]string{}
			}
			for _, issue := range issues {
				if unknown(issue) {
					if issue.rule == IgnoredError {
						reasons[issue.rule] = "go_package_error_binding_shadowed"
					} else {
						reasons[issue.rule] = "go_package_predeclared_binding_shadowed"
					}
				}
			}
			return slices.DeleteFunc(slices.Clone(issues), unknown), reasons
		}
		source.metrics.semanticIssues, source.metrics.semanticReasons = limit(source.metrics.semanticIssues, source.metrics.semanticReasons)
		source.metrics.functions = slices.Clone(source.metrics.functions)
		for j := range source.metrics.functions {
			function := &source.metrics.functions[j]
			function.semanticIssues, function.ruleReasons = limit(function.semanticIssues, function.ruleReasons)
		}
	}
}
