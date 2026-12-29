package staticanalysis

import (
	"context"
	"go/ast"
	"go/format"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
)

const (
	maxGoEvidenceBytes = 512 << 10
	maxGoEvidenceNodes = 64 << 10
	maxGoEvidenceDepth = 256
)

type goErrorProof struct {
	info  *types.Info
	scope *types.Scope
}

type goDiscard struct {
	call, function string
	slots          []int
	width          int
	pending        bool
}

func newGoErrorProof(ctx context.Context, file *ast.File, fset *token.FileSet) goErrorProof {
	physical := fset.File(file.Pos())
	if physical == nil || physical.Size() > maxGoEvidenceBytes || !goEvidenceWithinBudget(ctx, file) {
		return goErrorProof{}
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Implicits:  map[ast.Node]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Scopes:     map[ast.Node]*types.Scope{},
	}
	// A nil importer leaves external declarations opaque without opening dependencies.
	cfg := types.Config{Error: func(error) {}}
	_, _ = cfg.Check("review/"+file.Name.Name, fset, []*ast.File{file}, info)
	if ctx.Err() != nil {
		return goErrorProof{}
	}
	return goErrorProof{info: info}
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
		evidence.limitRule(IgnoredError, "go_semantic_budget_limit")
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
		evidence.limitRule(IgnoredError, "go_semantic_budget_limit")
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

func (proof goErrorProof) discardedDeclaration(evidence *semanticEvidence, physical *token.File, declaration *ast.GenDecl) {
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

func (proof goErrorProof) discardedAssignment(evidence *semanticEvidence, physical *token.File, values []ast.Expr, blanks []int, width int) {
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

func (proof goErrorProof) discardedCall(evidence *semanticEvidence, physical *token.File, call *ast.CallExpr, blanks []int, width int) {
	callee := ast.Unparen(call.Fun)
	typed := proof.info.Types[callee]
	if typed.IsType() {
		return
	}
	if typed.Type == nil {
		name := proof.packageTarget(callee)
		if _, selector := callee.(*ast.SelectorExpr); width > 0 || selector || name != "" {
			proof.recordDiscard(evidence, physical, call, goDiscard{function: name, width: width, slots: blanks, pending: true})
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
	actual := proof.info.TypeOf(call)
	if actual == nil || actual == types.Typ[types.Invalid] {
		proof.recordDiscard(evidence, physical, call, goDiscard{width: width, slots: blanks, pending: true})
		return
	}
	var discarded []int
	uncertain := false
	blank := 0
	for i := range sig.Results().Len() {
		if width > 0 {
			if blank == len(blanks) {
				break
			}
			if blanks[blank] != i {
				continue
			}
			blank++
		}
		result := sig.Results().At(i).Type()
		if tuple, ok := actual.(*types.Tuple); ok && i < tuple.Len() {
			result = tuple.At(i).Type()
		} else if sig.Results().Len() == 1 {
			result = actual
		}
		if types.Identical(result, types.Universe.Lookup("error").Type()) {
			discarded = append(discarded, i)
		} else if _, typeParam := types.Unalias(result).(*types.TypeParam); result == types.Typ[types.Invalid] || typeParam {
			uncertain = true
		}
	}
	if len(discarded) != 0 {
		proof.recordDiscard(evidence, physical, call, goDiscard{width: width, slots: discarded})
	}
	if uncertain {
		proof.recordDiscard(evidence, physical, call, goDiscard{width: width, slots: blanks, pending: true})
	}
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

const goDiscardMessage = "This call discards a result of type error"

func (proof goErrorProof) recordDiscard(evidence *semanticEvidence, physical *token.File, call *ast.CallExpr, data goDiscard) {
	span := branchSpan{start: physical.Offset(call.Pos()), end: physical.Offset(call.End())}
	var formatted strings.Builder
	// The positionless representation preserves literal identity across formatting edits.
	if span.end-span.start > 4096 || format.Node(&formatted, token.NewFileSet(), call) != nil {
		evidence.limitRule(IgnoredError, "go_semantic_budget_limit")
		return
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

func (proof goErrorProof) errorResults(ctx context.Context, file *ast.File) map[string][]bool {
	if proof.info == nil {
		return nil
	}
	results := map[string][]bool{}
	for _, node := range file.Decls {
		if ctx.Err() != nil {
			return nil
		}
		declaration, ok := node.(*ast.FuncDecl)
		if !ok || declaration.Recv != nil || declaration.Type.TypeParams != nil {
			continue
		}
		binding, known := proof.info.Defs[declaration.Name].(*types.Func)
		if !known {
			continue
		}
		signature, ok := binding.Type().(*types.Signature)
		if !ok {
			continue
		}
		values := make([]bool, signature.Results().Len())
		complete := true
		for i := range values {
			typ := signature.Results().At(i).Type()
			if typ == nil || typ.Underlying() == types.Typ[types.Invalid] {
				complete = false
				break
			}
			values[i] = types.Identical(typ, types.Universe.Lookup("error").Type())
		}
		if complete {
			results[declaration.Name.Name] = values
		}
	}
	return results
}

func resolveGoPackageDiscards(ctx context.Context, sources []analyzedSource) {
	type result struct {
		types  []bool
		proven bool
	}
	packages := map[string]map[string]result{}
	for _, source := range sources {
		if ctx.Err() != nil {
			return
		}
		pkg := path.Dir(source.path) + "#" + source.metrics.packageName
		if packages[pkg] == nil {
			packages[pkg] = map[string]result{}
		}
		for name := range source.metrics.goNames {
			values, available := source.metrics.goErrorResults[name]
			_, ambiguous := packages[pkg][name]
			packages[pkg][name] = result{values, available && !ambiguous && !source.metrics.goConstrained}
		}
	}
	for i := range sources {
		if ctx.Err() != nil {
			return
		}
		source := &sources[i]
		pkg := packages[path.Dir(source.path)+"#"+source.metrics.packageName]
		resolve := func(issues []semanticIssue, reasons map[RuleID]string) ([]semanticIssue, map[RuleID]string) {
			if !slices.ContainsFunc(issues, func(issue semanticIssue) bool { return issue.discard != nil && issue.discard.pending }) {
				return issues, reasons
			}
			updated := make([]semanticIssue, 0, len(issues))
			unknown := false
			for _, issue := range issues {
				data := issue.discard
				if data != nil && data.pending {
					signature, declared := pkg[data.function]
					if signature.proven && (data.width == 0 || data.width == len(signature.types)) {
						resolved := goDiscard{call: data.call, width: data.width}
						for slot, isError := range signature.types {
							if isError && (data.width == 0 || slices.Contains(data.slots, slot)) {
								resolved.slots = append(resolved.slots, slot)
							}
						}
						if len(resolved.slots) == 0 {
							continue
						}
						issue.key, issue.discard = resolved.key(), &resolved
					} else if data.width != 0 || data.function == "" || declared {
						unknown = true
					}
				}
				updated = append(updated, issue)
			}
			if unknown && reasons[IgnoredError] == "" {
				reasons = maps.Clone(reasons)
				if reasons == nil {
					reasons = map[RuleID]string{}
				}
				reasons[IgnoredError] = "ignored_error_result_unverified"
			}
			return updated, reasons
		}
		source.metrics.semanticIssues, source.metrics.semanticReasons = resolve(source.metrics.semanticIssues, source.metrics.semanticReasons)
		source.metrics.functions = slices.Clone(source.metrics.functions)
		for j := range source.metrics.functions {
			function := &source.metrics.functions[j]
			function.semanticIssues, function.ruleReasons = resolve(function.semanticIssues, function.ruleReasons)
		}
	}
}
