package staticanalysis

import (
	"context"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strconv"
	"strings"
)

type goBindings struct {
	ctx       context.Context
	file      *token.File
	info      *types.Info
	read      map[types.Object]bool
	unknown   map[types.Object]bool
	guards    map[*ast.Ident]*ast.TypeSwitchStmt
	selectors map[string]bool
	keys      branchBuilder
	scopeKeys map[*types.Scope]string
	callable  *types.Scope
}

func (unit goMetricFile) newGoBindings(ctx context.Context) *goBindings {
	b := &goBindings{
		ctx: ctx, file: unit.physical, info: unit.proof.info,
		read: map[types.Object]bool{}, unknown: map[types.Object]bool{},
		selectors: map[string]bool{}, guards: map[*ast.Ident]*ast.TypeSwitchStmt{},
		keys:      branchBuilder{ctx: ctx, source: unit.source.Content, tokens: unit.tokens},
		scopeKeys: map[*types.Scope]string{},
	}
	if b.info != nil {
		b.indexUses(unit.file)
	}
	return b
}

func (b *goBindings) indexUses(file *ast.File) {
	skip := map[*ast.Ident]bool{}
	scope := b.info.Scopes[file]
	for node := range ast.Preorder(file) {
		if b.ctx.Err() != nil {
			break
		}
		switch node := node.(type) {
		case *ast.AssignStmt:
			if node.Tok == token.ASSIGN || node.Tok == token.DEFINE {
				skipGoWrites(skip, node.Lhs...)
			}
		case *ast.RangeStmt:
			skipGoWrites(skip, node.Key, node.Value)
		case *ast.IfStmt:
			b.indexAlternatives(node)
		case *ast.TypeSwitchStmt:
			b.indexTypeSwitch(node)
		case *ast.SelectorExpr:
			// A selected member cannot read a namesake in the lexical scope.
			skip[node.Sel] = true
			b.indexSelector(node)
		case *ast.Ident:
			if !skip[node] {
				b.indexRead(scope, node)
			}
		}
	}
}

func skipGoWrites(skip map[*ast.Ident]bool, targets ...ast.Expr) {
	for _, target := range targets {
		if id, ok := ast.Unparen(target).(*ast.Ident); ok {
			skip[id] = true
		}
	}
}

func (b *goBindings) indexTypeSwitch(node *ast.TypeSwitchStmt) {
	if guard, ok := node.Assign.(*ast.AssignStmt); ok && len(guard.Lhs) == 1 {
		if id, ok := guard.Lhs[0].(*ast.Ident); ok {
			b.guards[id] = node
		}
	}
}

func (b *goBindings) indexRead(scope *types.Scope, id *ast.Ident) {
	if object := b.info.Uses[id]; object != nil {
		b.read[object] = true
		return
	}
	if id.Name == "_" || b.info.Defs[id] != nil {
		return
	}
	if variable, ok := goScopedBinding(scope, id).(*types.Var); ok {
		b.unknown[variable] = true
	}
}

func (b *goBindings) indexSelector(node *ast.SelectorExpr) {
	head, ok := ast.Unparen(node.X).(*ast.Ident)
	if !ok {
		return
	}
	object := b.info.Uses[head]
	if imported, ok := object.(*types.PkgName); object == nil || ok && !imported.Imported().Complete() {
		b.selectors[head.Name] = true
	}
}

func (b *goBindings) indexAlternatives(node *ast.IfStmt) {
	key := b.keys.key(b.span(node.Cond))
	if key == "" {
		return
	}
	if scope := b.info.Scopes[node.Body]; scope != nil {
		b.scopeKeys[scope] = key + ":then"
	}
	if alternative, ok := node.Else.(*ast.BlockStmt); ok {
		if scope := b.info.Scopes[alternative]; scope != nil {
			b.scopeKeys[scope] = key + ":else"
		}
	}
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
	if guard := b.guards[identifier]; guard != nil {
		b.typeSwitchRead(guard, identifier, evidence)
		return
	}
	declared := b.info.Defs[identifier]
	binding, known := declared.(*types.Var)
	if !known {
		if declared == nil && b.info.Uses[identifier] == nil {
			evidence.limitRule(UnusedVariable, "go_local_binding_unavailable")
		}
		return
	}
	if b.read[binding] {
		return
	}
	if b.unknown[binding] {
		evidence.limitRule(UnusedVariable, "go_local_reference_unproven")
		return
	}
	b.recordUnused(identifier, binding.Parent(), evidence)
}

func (b *goBindings) typeSwitchRead(guard *ast.TypeSwitchStmt, id *ast.Ident, evidence *semanticEvidence) {
	// Each case has a separate implicit variable, but the guard is a single declaration.
	reason := ""
	for _, clause := range guard.Body.List {
		binding, known := b.info.Implicits[clause].(*types.Var)
		if !known {
			reason = "go_local_binding_unavailable"
		} else if b.read[binding] {
			return
		} else if b.unknown[binding] {
			reason = "go_local_reference_unproven"
		}
	}
	if reason != "" {
		evidence.limitRule(UnusedVariable, reason)
		return
	}
	b.recordUnused(id, b.info.Scopes[guard], evidence)
}

func (b *goBindings) recordUnused(id *ast.Ident, scope *types.Scope, evidence *semanticEvidence) {
	evidence.record(UnusedVariable, b.span(id), b.scopeKey(scope)+id.Name,
		"The local variable has no reading reference, including in closures")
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
	eachGoPackageName(ctx, file, func(name string) { names[name] = true })
	return names
}

func ambiguousGoPackageNames(ctx context.Context, files []*ast.File) map[string]bool {
	seen := map[string]bool{}
	ambiguous := map[string]bool{}
	for _, file := range files {
		eachGoPackageName(ctx, file, func(name string) {
			if seen[name] && name != "_" && name != "init" {
				ambiguous[name] = true
			}
			seen[name] = true
		})
	}
	return ambiguous
}

func eachGoPackageName(ctx context.Context, file *ast.File, visit func(string)) {
	for _, statement := range file.Decls {
		if ctx.Err() != nil {
			return
		}
		switch declaration := statement.(type) {
		case *ast.FuncDecl:
			if declaration.Recv == nil {
				visit(declaration.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range declaration.Specs {
				visitGoSpecNames(spec, visit)
			}
		}
	}
}

func visitGoSpecNames(spec ast.Spec, visit func(string)) {
	switch definition := spec.(type) {
	case *ast.TypeSpec:
		visit(definition.Name.Name)
	case *ast.ValueSpec:
		for _, name := range definition.Names {
			visit(name.Name)
		}
	}
}

func shadowedNamesByPackage(ctx context.Context, sources []analyzedSource) map[goPackageVariant]shadowedGoNames {
	shadowed := map[goPackageVariant]shadowedGoNames{}
	for _, source := range sources {
		if ctx.Err() != nil {
			return nil
		}
		for _, variant := range goSourceVariant(source).visibleIn() {
			if shadowed[variant] == nil {
				shadowed[variant] = shadowedGoNames{}
			}
			shadowed[variant].add(source.metrics.goNames)
		}
	}
	return shadowed
}

func limitShadowedGoNames(ctx context.Context, sources []analyzedSource) {
	shadowed := shadowedNamesByPackage(ctx, sources)
	for i := range sources {
		if ctx.Err() != nil {
			return
		}
		source := &sources[i]
		bindings := shadowed[goSourceVariant(*source)]
		if len(bindings) == 0 {
			continue
		}
		metrics := &source.metrics
		metrics.semanticIssues, metrics.semanticReasons = bindings.limit(
			metrics.semanticIssues, metrics.semanticReasons,
		)
		metrics.functions = slices.Clone(metrics.functions)
		for j := range metrics.functions {
			function := &metrics.functions[j]
			function.semanticIssues, function.ruleReasons = bindings.limit(
				function.semanticIssues, function.ruleReasons,
			)
		}
	}
}

func limitConditionalGoBuiltins(evidence *semanticEvidence, names map[string]bool) {
	if len(names) == 0 {
		return
	}
	evidence.facts = slices.DeleteFunc(evidence.facts, func(fact semanticFact) bool {
		if !names[fact.predeclared] {
			return false
		}
		evidence.limitRule(fact.rule, "go_package_predeclared_binding_shadowed")
		return true
	})
}

type shadowedGoNames map[string]bool

func (names shadowedGoNames) add(packageNames map[string]bool) {
	for _, name := range []string{"panic", "true", "false", "error"} {
		if packageNames[name] {
			names[name] = true
		}
	}
}

func (names shadowedGoNames) unproven(issue semanticIssue) bool {
	if issue.rule == IgnoredError {
		// A local declaration named error cannot change the return type in an imported package.
		return names["error"] && (issue.discard == nil || !issue.discard.packageChecked)
	}
	return names[issue.predeclared]
}

func (names shadowedGoNames) limit(
	issues []semanticIssue, reasons map[RuleID]string,
) ([]semanticIssue, map[RuleID]string) {
	if !slices.ContainsFunc(issues, names.unproven) {
		return issues, reasons
	}
	reasons = maps.Clone(reasons)
	if reasons == nil {
		reasons = map[RuleID]string{}
	}
	for _, issue := range issues {
		if !names.unproven(issue) {
			continue
		}
		if issue.rule == IgnoredError {
			reasons[issue.rule] = "go_package_error_binding_shadowed"
		} else {
			reasons[issue.rule] = "go_package_predeclared_binding_shadowed"
		}
	}
	return slices.DeleteFunc(slices.Clone(issues), names.unproven), reasons
}
