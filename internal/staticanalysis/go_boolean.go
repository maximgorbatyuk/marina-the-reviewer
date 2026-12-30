package staticanalysis

import (
	"context"
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"
)

const (
	goCompoundTypeAlias = "\x00go-compound-alias:"
	goProvenBoolean     = "\x00go-bool"
)

type goBooleanParameter struct {
	name  string
	count int
}

func goBooleanParameters(typ *ast.FuncType, _ ast.Node, proof goErrorProof) []goBooleanParameter {
	if typ.Params == nil {
		return nil
	}
	var parameters []goBooleanParameter
	for _, field := range typ.Params.List {
		if name, candidate := proof.booleanCandidate(ast.Unparen(field.Type)); candidate {
			parameters = append(parameters, goBooleanParameter{name, max(1, len(field.Names))})
		}
	}
	return parameters
}

func (proof goErrorProof) booleanCandidate(expression ast.Expr) (string, bool) {
	switch expression.(type) {
	case *ast.Ident, *ast.SelectorExpr, *ast.IndexExpr, *ast.IndexListExpr:
	default:
		return "", false
	}
	if proof.info == nil {
		return "", true
	}
	if name, candidate, checked := proof.checkedBooleanCandidate(expression); checked {
		return name, candidate
	}
	if name, packageScoped := proof.goPackageTypeName(expression); packageScoped {
		return name, true
	}
	if proof.knownType(expression) {
		return goKnownBooleanCandidate(proof.info.TypeOf(expression))
	}
	if location := proof.importedType(expression); location != "" {
		return goImportedTypePrefix + location + "#", true
	}
	return "", true
}

func (proof goErrorProof) checkedBooleanCandidate(expression ast.Expr) (string, bool, bool) {
	if id, ok := expression.(*ast.Ident); ok && proof.ambiguousBinding(proof.info.Uses[id]) {
		return "", true, true
	}
	if !proof.packageChecked || !proof.knownType(expression) {
		return "", false, false
	}
	actual := proof.info.TypeOf(expression)
	if proof.pinnedRevision.shadowedPredeclaredType(actual, proof.conditionalNames) {
		return "", true, true
	}
	if types.Identical(actual, types.Typ[types.Bool]) {
		return goProvenBoolean, true, true
	}
	_, parameter := types.Unalias(actual).(*types.TypeParam)
	return "", false, !parameter
}

func (proof goErrorProof) goPackageTypeName(expression ast.Expr) (string, bool) {
	identifier, ok := expression.(*ast.Ident)
	if !ok {
		return "", false
	}
	object := proof.info.Uses[identifier]
	if object == nil {
		// An unchecked sibling may supply a binding, but declarations in test variants cannot.
		return identifier.Name, !proof.packageChecked
	}
	name, ok := object.(*types.TypeName)
	if !ok || goTypeParameterBinding(name) {
		return "", false
	}
	if name.Pkg() == nil || name.Parent() == name.Pkg().Scope() {
		return name.Name(), true
	}
	return "", false
}

func goKnownBooleanCandidate(actual types.Type) (string, bool) {
	switch typ := types.Unalias(actual).(type) {
	case *types.Basic:
		// A declaration in another pinned file can shadow a predeclared basic type.
		return typ.Name(), true
	case *types.TypeParam:
		constraint, ok := typ.Constraint().Underlying().(*types.Interface)
		// The builtin bool type has no methods to satisfy the constraint.
		return "", !ok || constraint.NumMethods() == 0
	default:
		return "", false
	}
}

type goBooleanPackage struct {
	names   map[string]bool
	aliases map[string]string
}

func indexGoBooleanPackages(ctx context.Context, sources []analyzedSource) map[goPackageVariant]goBooleanPackage {
	packages := make(map[goPackageVariant]goBooleanPackage)
	for _, source := range sources {
		if ctx.Err() != nil {
			break
		}
		for _, variant := range goSourceVariant(source).visibleIn() {
			group, exists := packages[variant]
			if !exists {
				group = goBooleanPackage{names: map[string]bool{}, aliases: map[string]string{}}
				packages[variant] = group
			}
			group.add(source.metrics)
		}
	}
	return packages
}

func (group goBooleanPackage) add(metrics sourceMetrics) {
	for _, part := range metrics.types {
		if !part.extension {
			group.names[part.name] = true
		}
	}
	for name, target := range metrics.typeAliases {
		if compound, found := strings.CutPrefix(name, goCompoundTypeAlias); found {
			name = compound
		} else if metrics.typeAliases[goCompoundTypeAlias+name] != "" || strings.HasSuffix(target, "#") {
			continue
		}
		if prior, exists := group.aliases[name]; exists && prior != target {
			target = "?"
		}
		group.aliases[name] = target
	}
}

func resolveGoBooleanParameters(ctx context.Context, sources []analyzedSource, modules map[string]string) {
	packages := indexGoBooleanPackages(ctx, sources)
	for i := range sources {
		if ctx.Err() != nil {
			return
		}
		source := &sources[i]
		group := packages[goSourceVariant(*source)]
		source.metrics.functions = slices.Clone(source.metrics.functions)
		for j := range source.metrics.functions {
			function := &source.metrics.functions[j]
			group.apply(function, modules)
		}
	}
}

func (group goBooleanPackage) apply(function *functionMetrics, modules map[string]string) {
	count, unknown, external := 0, 0, 0
	for _, parameter := range function.goBooleanParams {
		name := group.resolveAlias(parameter.name)
		if group.names[name] || name == goCompoundTypeAlias {
			continue
		}
		if name == goProvenBoolean || name == types.Typ[types.Bool].Name() {
			count += parameter.count
		} else if !typeScalar(Go, name) {
			unknown += parameter.count
			if goExternalImport(goImportedTypePath(name), modules) {
				external += parameter.count
			}
		}
	}
	function.values = maps.Clone(function.values)
	function.values[MaxBooleanParameters] = count
	function.booleanUnknown, function.goBooleanExternal = unknown, external
}

func (group goBooleanPackage) resolveAlias(name string) string {
	for range maxGoBindingDepth {
		target := group.aliases[name]
		if target == "" {
			return name
		}
		name = target
	}
	return name
}
