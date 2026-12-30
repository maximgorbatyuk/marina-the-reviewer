package staticanalysis

import (
	"context"
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"strconv"
	"strings"
)

const (
	maxGoEvidenceBytes    = 512 << 10
	maxGoEvidenceNodes    = 64 << 10
	maxGoEvidenceDepth    = 256
	goSemanticBudgetLimit = "go_semantic_budget_limit"
)

type goErrorProof struct {
	goValueFacts
	scope            *types.Scope
	packageChecked   bool
	conditionalNames map[string]bool
	ambiguousNames   map[string]bool
	pinnedRevision   *goPinnedRevision
	moduleRoot       string
}

type goDiscard struct {
	call, function string
	slots          []int
	width          int
	pending        bool
	packageChecked bool
	importPaths    []string
	typeArguments  int
	arguments      int
	spread         bool
}

func newGoErrorProof(
	ctx context.Context, file *ast.File, fset *token.FileSet, packageNames map[string]bool,
) goErrorProof {
	physical := fset.File(file.Pos())
	if physical == nil || physical.Size() > maxGoEvidenceBytes || !goEvidenceWithinBudget(ctx, file) {
		return goErrorProof{}
	}
	facts, _ := checkGoTypeFacts("review/"+file.Name.Name, fset, []*ast.File{file}, nil)
	values := newGoValueFacts(facts)
	values.addFile(ctx, file, packageNames)
	proof := goProofFromFacts(ctx, values, file)
	proof.ambiguousNames = ambiguousGoPackageNames(ctx, []*ast.File{file})
	return proof
}

func goEvidenceWithinBudget(ctx context.Context, file *ast.File) bool {
	depth, nodes := 0, 0
	allowed := true
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			depth--
			return false
		}
		if !allowed {
			return false
		}
		if ctx.Err() != nil || depth >= maxGoEvidenceDepth || nodes >= maxGoEvidenceNodes {
			allowed = false
			return false
		}
		depth++
		nodes++
		return true
	})
	return allowed
}

func (proof goErrorProof) collect(ctx context.Context, site *goMetricSite, physical *token.File) semanticEvidence {
	var evidence semanticEvidence
	if proof.info == nil {
		evidence.limitRule(IgnoredError, goSemanticBudgetLimit)
		return evidence
	}
	if _, direct := site.node.(*ast.FuncDecl); direct {
		proof.scope = proof.info.Scopes[site.typ]
	}
	ast.Inspect(site.body, func(node ast.Node) bool {
		if ctx.Err() != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ExprStmt:
			if call, ok := ast.Unparen(node.X).(*ast.CallExpr); ok {
				proof.discardedCall(&evidence, physical, call, nil, 0)
			}
		case *ast.GoStmt:
			proof.discardedCall(&evidence, physical, node.Call, nil, 0)
		case *ast.DeferStmt:
			proof.discardedCall(&evidence, physical, node.Call, nil, 0)
		case *ast.AssignStmt:
			if node.Tok == token.ASSIGN || node.Tok == token.DEFINE {
				var blanks []int
				for i, expr := range node.Lhs {
					if id, ok := ast.Unparen(expr).(*ast.Ident); ok && id.Name == "_" {
						blanks = append(blanks, i)
					}
				}
				proof.discardedAssignment(&evidence, physical, node.Rhs, blanks, len(node.Lhs))
			}
		case *ast.GenDecl:
			if node.Tok == token.VAR {
				proof.discardedDeclaration(&evidence, physical, node)
			}
		}
		return true
	})
	return evidence
}

func (proof goErrorProof) collectPackage(ctx context.Context, file *ast.File, physical *token.File) semanticEvidence {
	var evidence semanticEvidence
	if proof.info == nil {
		evidence.limitRule(IgnoredError, goSemanticBudgetLimit)
		return evidence
	}
	proof.scope = proof.info.Scopes[file]
	for _, declaration := range file.Decls {
		if ctx.Err() != nil {
			break
		}
		if vars, ok := declaration.(*ast.GenDecl); ok && vars.Tok == token.VAR {
			proof.discardedDeclaration(&evidence, physical, vars)
		}
	}
	return evidence
}

func (proof goErrorProof) discardedDeclaration(
	evidence *semanticEvidence, physical *token.File, declaration *ast.GenDecl,
) {
	for _, spec := range declaration.Specs {
		values, ok := spec.(*ast.ValueSpec)
		if !ok {
			continue
		}
		var blanks []int
		for i, name := range values.Names {
			if name.Name == "_" {
				blanks = append(blanks, i)
			}
		}
		proof.discardedAssignment(evidence, physical, values.Values, blanks, len(values.Names))
	}
}

func (proof goErrorProof) discardedAssignment(
	evidence *semanticEvidence, physical *token.File, values []ast.Expr, blanks []int, width int,
) {
	if len(blanks) == 0 || len(values) == 0 {
		return
	}
	if len(values) == 1 {
		if call, ok := ast.Unparen(values[0]).(*ast.CallExpr); ok {
			proof.discardedCall(evidence, physical, call, blanks, width)
		}
		return
	}
	if len(values) != width {
		return
	}
	for _, blank := range blanks {
		if call, ok := ast.Unparen(values[blank]).(*ast.CallExpr); ok {
			proof.discardedCall(evidence, physical, call, []int{0}, 1)
		}
	}
}

func (proof goErrorProof) discardedCall(
	evidence *semanticEvidence, physical *token.File, call *ast.CallExpr, blanks []int, width int,
) {
	callee := ast.Unparen(call.Fun)
	if proof.unstableCallBinding(callee) {
		evidence.limitRule(IgnoredError, discardUnverified)
		return
	}
	typed := proof.info.Types[callee]
	if typed.IsType() {
		return
	}
	pending := goDiscard{width: width, slots: blanks, pending: true, packageChecked: proof.packageChecked}
	if typed.Type == nil || typed.Type == types.Typ[types.Invalid] {
		if proof.describeUnknownCallee(callee, call, &pending) {
			proof.recordDiscard(evidence, physical, call, pending)
		}
		return
	}
	sig, ok := typed.Type.Underlying().(*types.Signature)
	if !ok || sig.Results().Len() == 0 {
		return
	}
	if width > 0 && width != sig.Results().Len() {
		return
	}
	proof.recordGoCallResults(evidence, physical, call, sig.Results(), pending)
}

func (proof goErrorProof) recordGoCallResults(
	evidence *semanticEvidence, physical *token.File, call *ast.CallExpr, results *types.Tuple, pending goDiscard,
) {
	actual := proof.info.TypeOf(call)
	typed := actual != nil && actual != types.Typ[types.Invalid]
	if !typed {
		actual = results
	}
	generic := proof.explicitGenericResults(call.Fun)
	discarded, unresolved, shadowed := proof.discardedGoErrors(results, actual, generic, pending)
	if shadowed {
		evidence.limitRule(IgnoredError, goErrorBindingShadowed)
	}
	switch {
	case len(discarded) == 0:
	case typed && !proof.errorWithin(call):
		proof.recordDiscard(evidence, physical, call, goDiscard{
			width: pending.width, slots: discarded, packageChecked: pending.packageChecked,
		})
	default:
		unresolved = append(unresolved, discarded...)
	}
	if len(unresolved) == 0 {
		return
	}
	callee := ast.Unparen(call.Fun)
	proof.describeUnknownCallee(callee, call, &pending)
	pending.importPaths = proof.discardedResultOrigins(callee, unresolved, pending.importPaths)
	proof.recordDiscard(evidence, physical, call, pending)
}

func (proof goErrorProof) unstableCallBinding(callee ast.Expr) bool {
	if base, _ := goIndexParts(callee); base != nil {
		callee = ast.Unparen(base)
	}
	id, ok := callee.(*ast.Ident)
	if !ok {
		return false
	}
	object := proof.info.Uses[id]
	conditional := proof.conditionalNames[id.Name] && (object == nil || object.Pkg() == nil)
	return conditional || proof.ambiguousBinding(object)
}

func (proof goErrorProof) ambiguousBinding(object types.Object) bool {
	if object == nil || object.Pkg() == nil {
		return false
	}
	return object.Parent() == object.Pkg().Scope() && proof.ambiguousNames[object.Name()]
}

func (proof goErrorProof) describeUnknownCallee(callee ast.Expr, call *ast.CallExpr, pending *goDiscard) bool {
	pending.function = proof.packageTarget(callee)
	pending.importPaths = proof.externalValueOrigins(callee)
	if base, args := goIndexParts(callee); base != nil && proof.typeApplicationBase(callee) != nil {
		pending.function = proof.packageTarget(ast.Unparen(base))
		pending.typeArguments = len(args)
		pending.arguments = len(call.Args)
		pending.spread = call.Ellipsis.IsValid()
	}
	switch callee.(type) {
	case *ast.SelectorExpr, *ast.IndexExpr, *ast.IndexListExpr:
		return true
	}
	return pending.width > 0 || pending.function != "" || len(pending.importPaths) != 0
}

func (proof goErrorProof) discardedGoErrors(
	results *types.Tuple, actual types.Type, generic *types.Tuple, pending goDiscard,
) (discarded, uncertain []int, shadowed bool) {
	for i := range results.Len() {
		if pending.width > 0 {
			if len(pending.slots) == 0 {
				break
			}
			if pending.slots[0] != i {
				continue
			}
			pending.slots = pending.slots[1:]
		}
		result := goCallResult(results, actual, i)
		names := proof.conditionalResultNames(results.At(i), generic, i)
		if proof.pinnedRevision.shadowedPredeclaredType(result, names) {
			shadowed = true
			continue
		}
		switch classifyGoErrorResult(result) {
		case goErrorResultProven:
			discarded = append(discarded, i)
		case goErrorResultUnknown:
			uncertain = append(uncertain, i)
		}
	}
	return discarded, uncertain, shadowed
}

func (proof goErrorProof) conditionalResultNames(result *types.Var, generic *types.Tuple, slot int) map[string]bool {
	if slot < generic.Len() {
		if _, parameter := types.Unalias(generic.At(slot).Type()).(*types.TypeParam); parameter {
			return proof.conditionalNames
		}
	}
	return proof.conditionalPackageNames(result.Pkg())
}

func (facts goTypeFacts) explicitGenericResults(callee ast.Expr) *types.Tuple {
	base, _ := goIndexParts(callee)
	if base == nil {
		return nil
	}
	if actual := facts.info.TypeOf(base); actual != nil {
		if signature, ok := actual.Underlying().(*types.Signature); ok && signature.TypeParams().Len() > 0 {
			return signature.Results()
		}
	}
	return nil
}

func goCallResult(results *types.Tuple, actual types.Type, slot int) types.Type {
	if tuple, ok := actual.(*types.Tuple); ok && slot < tuple.Len() {
		return tuple.At(slot).Type()
	}
	if results.Len() == 1 {
		return actual
	}
	return results.At(slot).Type()
}

func (proof goErrorProof) packageTarget(callee ast.Expr) string {
	identifier, ok := callee.(*ast.Ident)
	if !ok || proof.scope == nil || proof.info.Uses[identifier] != nil {
		return ""
	}
	scope := proof.scope.Innermost(identifier.Pos())
	if scope == nil {
		return ""
	}
	if _, object := scope.LookupParent(identifier.Name, identifier.Pos()); object != nil {
		return ""
	}
	return identifier.Name
}

var goBuiltinErrorType = types.Universe.Lookup("error").Type()

const (
	goDiscardMessage       = "This call discards a result of type error"
	discardUnverified      = "ignored_error_result_unverified"
	goErrorBindingShadowed = "go_package_error_binding_shadowed"
)

func (proof goErrorProof) recordDiscard(
	evidence *semanticEvidence, physical *token.File, call *ast.CallExpr, data goDiscard,
) {
	span := branchSpan{start: physical.Offset(call.Pos()), end: physical.Offset(call.End())}
	var formatted strings.Builder
	// The positionless representation preserves literal identity across formatting edits.
	if span.end-span.start > 4096 || format.Node(&formatted, token.NewFileSet(), call) != nil {
		evidence.limitRule(IgnoredError, goSemanticBudgetLimit)
		return
	}
	if data.pending && len(data.importPaths) > 0 && proof.hasUnresolvedLocalOperand(call) {
		data.importPaths = nil
	}
	data.call = formatted.String()
	count := len(evidence.facts)
	evidence.record(IgnoredError, span, data.key(), goDiscardMessage)
	if len(evidence.facts) > count {
		evidence.facts[count].discard = &data
	}
}

func (d goDiscard) key() string {
	var key strings.Builder
	for _, i := range d.slots {
		key.WriteString(strconv.Itoa(i))
		key.WriteByte(':')
	}
	key.WriteString(d.call)
	return key.String()
}

func (proof goErrorProof) errorResults(ctx context.Context, file *ast.File) map[string]goErrorSignature {
	if proof.info == nil {
		return nil
	}
	results := map[string]goErrorSignature{}
	for _, node := range file.Decls {
		if ctx.Err() != nil {
			return nil
		}
		declaration, ok := node.(*ast.FuncDecl)
		if !ok || declaration.Recv != nil {
			continue
		}
		if signature, ok := goDeclaredErrorSignature(proof.info.Defs[declaration.Name]); ok {
			results[declaration.Name.Name] = signature
		}
	}
	return results
}
