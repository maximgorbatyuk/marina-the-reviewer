package staticanalysis

import (
	"go/ast"
	"go/token"
	"go/types"
)

func (proof goValueFacts) recordResultTypes(declaration *ast.FuncDecl) {
	binding := proof.info.Defs[declaration.Name]
	if binding == nil {
		return
	}
	proof.values[binding] = goValueBinding{typ: declaration.Type}
	var results []ast.Expr
	if declaration.Type.Results != nil {
		for _, field := range declaration.Type.Results.List {
			for range max(1, len(field.Names)) {
				results = append(results, field.Type)
			}
		}
	}
	proof.results[binding] = results
}

func (proof goValueFacts) recordRangeValues(statement *ast.RangeStmt) {
	if statement.Tok != token.DEFINE {
		return
	}
	// Both bindings use the same range expression, even if it yields two values.
	for _, target := range []ast.Expr{statement.Key, statement.Value} {
		if name, ok := target.(*ast.Ident); ok && name.Name != "_" {
			if binding := proof.info.Defs[name]; binding != nil {
				proof.values[binding] = goValueBinding{initializer: statement.X}
			}
		}
	}
}

func (proof goValueFacts) recordFieldValues(field *ast.Field) {
	if len(field.Names) > 0 {
		proof.recordImportedValues(field.Names, field.Type, nil)
		return
	}
	expression := ast.Unparen(field.Type)
	if pointer, ok := expression.(*ast.StarExpr); ok {
		expression = ast.Unparen(pointer.X)
	}
	if base, _ := goIndexParts(expression); base != nil {
		expression = ast.Unparen(base)
	}
	if selector, ok := expression.(*ast.SelectorExpr); ok {
		expression = selector.Sel
	}
	name, ok := expression.(*ast.Ident)
	if !ok {
		return
	}
	if fieldBinding, ok := proof.info.Defs[name].(*types.Var); ok && fieldBinding.Embedded() {
		proof.values[fieldBinding] = goValueBinding{typ: field.Type}
	}
}

func (proof goValueFacts) callResultTypes(callee ast.Expr) ([]ast.Expr, bool) {
	results, known := proof.results[proof.callResultBinding(callee)]
	return results, known
}

func (proof goValueFacts) callResultBinding(callee ast.Expr) types.Object {
	if base, _ := goIndexParts(callee); base != nil {
		if proof.typeApplicationBase(callee) == nil || proof.errorWithin(callee) {
			return nil
		}
		callee = base
	}
	var identifier *ast.Ident
	switch expression := ast.Unparen(callee).(type) {
	case *ast.Ident:
		identifier = expression
	case *ast.SelectorExpr:
		identifier = expression.Sel
	default:
		return nil
	}
	return proof.info.Uses[identifier]
}

func (proof goValueFacts) discardedResultOrigins(callee ast.Expr, slots []int, fallback []string) []string {
	results, known := proof.callResultTypes(callee)
	if !known {
		return fallback
	}
	var origins []string
	for _, slot := range slots {
		if slot >= len(results) {
			return nil
		}
		taken := proof.opaqueTypeOrigins(results[slot])
		if len(taken) == 0 {
			return nil
		}
		origins = append(origins, taken...)
	}
	return origins
}

func (proof goValueFacts) externalValueOrigins(node ast.Expr) []string {
	slot := 0
	for range maxGoBindingDepth {
		switch expression := ast.Unparen(node).(type) {
		case *ast.Ident:
			binding := proof.values[proof.info.Uses[expression]]
			if binding.typ != nil || binding.initializer == nil {
				return proof.bindingTypeOrigins(binding, expression)
			}
			node, slot = binding.initializer, binding.result
		case *ast.CallExpr:
			if origins, known := proof.callResultOrigins(expression.Fun, slot); known {
				return origins
			}
			node, slot = expression.Fun, 0
		case *ast.SelectorExpr:
			if origins, bound := proof.selectorOrigins(expression); bound {
				return origins
			}
			node = expression.X
		case *ast.CompositeLit:
			return proof.opaqueTypeOrigins(expression.Type)
		case *ast.StarExpr:
			node = expression.X
		default:
			node = proof.typeApplicationBase(expression)
		}
		if node == nil {
			break
		}
	}
	return nil
}

func (proof goValueFacts) callResultOrigins(callee ast.Expr, slot int) ([]string, bool) {
	results, known := proof.callResultTypes(callee)
	if !known || slot >= len(results) {
		return nil, known
	}
	return proof.opaqueTypeOrigins(results[slot]), true
}

func (proof goValueFacts) bindingTypeOrigins(binding goValueBinding, identifier *ast.Ident) []string {
	if binding.typ != nil {
		return proof.opaqueTypeOrigins(binding.typ)
	}
	return proof.opaqueTypeOrigins(identifier)
}

func (proof goValueFacts) selectorOrigins(expression *ast.SelectorExpr) ([]string, bool) {
	if location := proof.importPath(expression.X); location != "" {
		return []string{location}, true
	}
	if binding := proof.values[proof.info.Uses[expression.Sel]]; binding.typ != nil {
		return proof.opaqueTypeOrigins(binding.typ), true
	}
	return nil, false
}

func (proof goValueFacts) opaqueTypeOrigins(node ast.Expr) []string {
	budget := maxGoBindingDepth
	return proof.collectOpaqueTypeOrigins(node, &budget)
}

func (proof goValueFacts) collectOpaqueTypeOrigins(node ast.Expr, budget *int) []string {
	for node != nil && *budget > 0 {
		*budget--
		switch expression := ast.Unparen(node).(type) {
		case *ast.Ident:
			node = proof.aliases[proof.info.Uses[expression]]
		case *ast.StarExpr:
			node = expression.X
		case *ast.SelectorExpr:
			if location := proof.importPath(expression.X); location != "" {
				return []string{location}
			}
			return nil
		default:
			base, args := goIndexParts(expression)
			return proof.applicationOrigins(base, args, budget)
		}
	}
	return nil
}

func (proof goValueFacts) applicationOrigins(base ast.Expr, args []ast.Expr, budget *int) []string {
	origins := proof.collectOpaqueTypeOrigins(base, budget)
	if len(origins) == 0 {
		return nil
	}
	for _, arg := range args {
		if proof.typeArgumentKnown(arg) {
			continue
		}
		extra := proof.collectOpaqueTypeOrigins(arg, budget)
		if len(extra) == 0 {
			return nil
		}
		origins = append(origins, extra...)
	}
	return origins
}

func goExternalOrigins(origins []string, modules map[string]string) bool {
	for _, location := range origins {
		if !goExternalImport(location, modules) {
			return false
		}
	}
	return len(origins) != 0
}

func (proof goErrorProof) hasUnresolvedLocalOperand(call *ast.CallExpr) bool {
	operands := goOperandFacts{
		goValueFacts: proof.goValueFacts, remaining: 32 * maxGoBindingDepth,
		index: proof.pinnedRevision, moduleRoot: proof.moduleRoot,
	}
	if proof.pinnedRevision != nil {
		operands.modules = proof.pinnedRevision.modules.externalEvidence()
	}
	_, unresolved := operands.scan(call)
	return unresolved
}

type goOperandFacts struct {
	goValueFacts
	modules    map[string]string
	remaining  int
	index      *goPinnedRevision
	moduleRoot string
}

func (proof *goOperandFacts) scan(root ast.Expr) (bool, bool) {
	external, unresolved := false, false
	ast.PreorderStack(root, nil, func(node ast.Node, stack []ast.Node) bool {
		if unresolved {
			return false
		}
		if proof.remaining == 0 {
			unresolved = true
			return false
		}
		proof.remaining--
		switch expression := node.(type) {
		case *ast.BlockStmt:
			return goInspectOperandBody(stack)
		case *ast.SelectorExpr:
			found, missing := proof.selector(expression)
			external, unresolved = external || found, missing
			return false
		case *ast.Ident:
			found, missing := proof.identifier(expression)
			external, unresolved = external || found, missing
		default:
			// An opaque sibling cannot account for errors in a separate operand.
			if operand, ok := node.(ast.Expr); ok && operand != root && proof.diagnosticOperand(operand) {
				found, missing := proof.scan(operand)
				external, unresolved = external || found, missing || !found
				return false
			}
		}
		return true
	})
	return external, unresolved
}

func goInspectOperandBody(stack []ast.Node) bool {
	literal, ok := stack[len(stack)-1].(*ast.FuncLit)
	if !ok {
		return true
	}
	for i := len(stack) - 2; i >= 0; i-- {
		switch parent := stack[i].(type) {
		case *ast.ParenExpr:
			continue
		case *ast.CallExpr:
			return ast.Unparen(parent.Fun) == literal
		default:
			return false
		}
	}
	return false
}

func (proof *goOperandFacts) diagnosticOperand(expression ast.Expr) bool {
	switch expression.(type) {
	case *ast.BinaryExpr, *ast.CallExpr, *ast.UnaryExpr, *ast.IndexExpr, *ast.IndexListExpr,
		*ast.SliceExpr, *ast.TypeAssertExpr, *ast.CompositeLit, *ast.StarExpr:
		return proof.errorWithin(expression) && !proof.knownType(expression)
	default:
		return false
	}
}

func (proof *goOperandFacts) selector(selector *ast.SelectorExpr) (bool, bool) {
	binding := proof.info.Uses[selector.Sel]
	if path := proof.importPath(selector.X); path != "" && binding == nil {
		external := goExternalImport(path, proof.modules)
		return external, !external
	}
	external, unresolved := proof.scan(selector.X)
	if unresolved {
		return external, true
	}
	if binding == nil {
		if external || !proof.errorWithin(selector.Sel) {
			return external, false
		}
		return proof.embeddedSelector(selector.X)
	}
	found, missing := proof.binding(binding)
	return external || found, missing
}

func (proof *goOperandFacts) embeddedSelector(receiver ast.Expr) (bool, bool) {
	actual := proof.info.TypeOf(receiver)
	if actual == nil {
		return false, true
	}
	if pointer, ok := actual.Underlying().(*types.Pointer); ok {
		actual = pointer.Elem()
	}
	structure, ok := actual.Underlying().(*types.Struct)
	if !ok {
		return false, true
	}
	external := false
	for i := range structure.NumFields() {
		if proof.remaining == 0 {
			return external, true
		}
		proof.remaining--
		field := structure.Field(i)
		if !field.Embedded() {
			continue
		}
		found, unresolved := proof.variable(field)
		if unresolved {
			return external, true
		}
		external = external || found
	}
	return external, !external
}

func (proof *goOperandFacts) identifier(identifier *ast.Ident) (bool, bool) {
	binding := proof.info.Uses[identifier]
	if binding == nil {
		binding = goScopedBinding(proof.fileScope, identifier)
		if binding == nil {
			return false, proof.errorWithin(identifier)
		}
	}
	return proof.binding(binding)
}

func (proof *goOperandFacts) binding(binding types.Object) (bool, bool) {
	switch binding := binding.(type) {
	case *types.Var:
		return proof.variable(binding)
	case *types.Func:
		if proof.signatureInvalid(binding.Signature()) {
			return proof.bindingSource(binding)
		}
	case *types.TypeName:
		if binding.Type() != nil && binding.Type().Underlying() == types.Typ[types.Invalid] {
			return proof.source(proof.aliases[binding], 0)
		}
	}
	return false, false
}

func (proof *goOperandFacts) variable(variable *types.Var) (bool, bool) {
	if value := proof.values[variable]; value.typ != nil && value.initializer != nil {
		if _, unresolved := proof.scan(value.initializer); unresolved {
			return false, true
		}
	}
	if !proof.typeInvalid(variable.Type()) {
		return false, false
	}
	return proof.bindingSource(variable)
}

func (proof *goOperandFacts) bindingSource(binding types.Object) (bool, bool) {
	original := proof.goValueFacts
	proof.goValueFacts = proof.bindingFacts(binding)
	defer func() { proof.goValueFacts = original }()
	value := proof.values[binding]
	source := value.typ
	if source == nil {
		source = value.initializer
	}
	return proof.source(source, value.result)
}

func (proof *goOperandFacts) typeInvalid(actual types.Type) bool {
	// Several aliases can share a signature, so type inspection uses the operand budget.
	for range maxGoBindingDepth {
		if proof.remaining == 0 {
			return true
		}
		proof.remaining--
		switch actualType := types.Unalias(actual).(type) {
		case interface{ Elem() types.Type }:
			actual = actualType.Elem()
		case *types.Signature:
			return proof.signatureInvalid(actualType)
		default:
			return actual.Underlying() == types.Typ[types.Invalid]
		}
	}
	return true
}

func (proof *goOperandFacts) signatureInvalid(signature *types.Signature) bool {
	for _, tuple := range []*types.Tuple{signature.Params(), signature.Results()} {
		for i := range tuple.Len() {
			if proof.typeInvalid(tuple.At(i).Type()) {
				return true
			}
		}
	}
	return false
}

func (proof *goOperandFacts) source(source ast.Expr, slot int) (bool, bool) {
	if source == nil {
		return false, true
	}
	external, unresolved := proof.scan(source)
	if call, ok := ast.Unparen(source).(*ast.CallExpr); ok && !unresolved {
		found, missing := proof.callResult(call, slot)
		external, unresolved = external || found, missing
	}
	return external, unresolved || !external
}

func (proof *goOperandFacts) callResult(call *ast.CallExpr, slot int) (bool, bool) {
	binding := proof.callResultBinding(call.Fun)
	original := proof.goValueFacts
	proof.goValueFacts = proof.bindingFacts(binding)
	defer func() { proof.goValueFacts = original }()
	results := proof.results[binding]
	if slot < len(results) {
		return proof.scan(results[slot])
	}
	return false, false
}

func (proof *goOperandFacts) bindingFacts(binding types.Object) goValueFacts {
	if proof.index == nil || binding == nil || binding.Pkg() == nil {
		return proof.goValueFacts
	}
	if _, known := proof.values[binding]; known {
		return proof.goValueFacts
	}
	if _, known := proof.results[binding]; known {
		return proof.goValueFacts
	}
	location := goModuleImport{proof.moduleRoot, binding.Pkg().Path()}
	pkg := proof.index.checked[proof.index.imports[location]]
	if pkg.bindings != binding.Pkg() {
		return proof.goValueFacts
	}
	return pkg.goValueFacts
}

func recordGoTypeSwitchValues(proof goValueFacts, statement *ast.TypeSwitchStmt) {
	assign, ok := statement.Assign.(*ast.AssignStmt)
	if !ok || len(assign.Rhs) != 1 {
		return
	}
	guard, ok := ast.Unparen(assign.Rhs[0]).(*ast.TypeAssertExpr)
	if !ok {
		return
	}
	for _, node := range statement.Body.List {
		clause, ok := node.(*ast.CaseClause)
		if !ok {
			continue
		}
		binding := proof.info.Implicits[clause]
		if binding == nil {
			continue
		}
		proof.values[binding] = goTypeSwitchValue(guard.X, clause.List)
	}
}

func goTypeSwitchValue(value ast.Expr, cases []ast.Expr) goValueBinding {
	if len(cases) == 1 {
		if id, ok := ast.Unparen(cases[0]).(*ast.Ident); !ok || id.Name != "nil" {
			return goValueBinding{typ: cases[0], initializer: value}
		}
	}
	return goValueBinding{initializer: value}
}
