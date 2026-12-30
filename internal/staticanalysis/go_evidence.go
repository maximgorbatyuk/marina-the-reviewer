package staticanalysis

import (
	"context"
	"errors"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/mod/module"
)

const (
	goImportedTypePrefix = "\x00go-import:"
	maxGoBindingDepth    = 24
)

type goValueFacts struct {
	goTypeFacts
	fileScope *types.Scope
	imports   map[types.Object]string
	values    map[types.Object]goValueBinding
	aliases   map[types.Object]ast.Expr
	results   map[types.Object][]ast.Expr
}

type goTypeFacts struct {
	info   *types.Info
	errors []token.Pos
}

func checkGoTypeFacts(location string, fset *token.FileSet, files []*ast.File,
	importer types.Importer) (goTypeFacts, *types.Package) {
	facts := goTypeFacts{info: newGoTypesInfo()}
	cfg := types.Config{Importer: importer, Error: func(err error) {
		var diagnostic types.Error
		if errors.As(err, &diagnostic) {
			facts.errors = append(facts.errors, diagnostic.Pos)
		}
	}}
	pkg, _ := cfg.Check(location, fset, files, facts.info)
	slices.Sort(facts.errors)
	return facts, pkg
}

func newGoTypesInfo() *types.Info {
	return &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Implicits:  map[ast.Node]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Scopes:     map[ast.Node]*types.Scope{},
	}
}

func goProofFromFacts(ctx context.Context, values goValueFacts, file *ast.File) goErrorProof {
	if ctx.Err() != nil {
		return goErrorProof{}
	}
	values.fileScope = values.info.Scopes[file]
	return goErrorProof{goValueFacts: values}
}

func (facts goTypeFacts) errorWithin(node ast.Node) bool {
	i, _ := slices.BinarySearch(facts.errors, node.Pos())
	return i < len(facts.errors) && facts.errors[i] < node.End()
}

func goImportBindings(
	file *ast.File, info *types.Info, packageNames map[string]bool,
) map[types.Object]string {
	names := make(map[string]int)
	var imported []*types.PkgName
	for _, spec := range file.Imports {
		object := info.Implicits[spec]
		if spec.Name != nil {
			object = info.Defs[spec.Name]
		}
		if pkg, ok := object.(*types.PkgName); ok {
			names[pkg.Name()]++
			imported = append(imported, pkg)
		}
	}
	bindings := make(map[types.Object]string)
	for _, pkg := range imported {
		if names[pkg.Name()] != 1 || packageNames[pkg.Name()] {
			continue
		}
		location := pkg.Imported().Path()
		switch pkg.Name() {
		case ".", "_":
			continue
		}
		if !strings.HasPrefix(location, ".") && module.CheckImportPath(location) == nil {
			bindings[pkg] = location
		}
	}
	return bindings
}

func (proof goValueFacts) importPath(node ast.Expr) string {
	if id, ok := ast.Unparen(node).(*ast.Ident); ok && proof.info != nil {
		binding := proof.info.Uses[id]
		if binding == nil {
			binding = goScopedBinding(proof.fileScope, id)
		}
		return proof.imports[binding]
	}
	return ""
}

func (proof goErrorProof) typeReference(node ast.Expr) string {
	for expression := node; expression != nil; {
		switch typed := ast.Unparen(expression).(type) {
		case *ast.StarExpr:
			expression = typed.X
		case *ast.Ident:
			if goReferenceIsTypeParameter(proof, typed) {
				return ""
			}
			return typed.Name
		case *ast.SelectorExpr:
			if location := proof.importPath(typed.X); location != "" {
				return goImportedTypePrefix + location + "#" + typed.Sel.Name
			}
			return goNominalType(node)
		default:
			expression = proof.typeApplicationBase(typed)
		}
	}
	return goNominalType(node)
}

func (proof goValueFacts) typeApplicationBase(node ast.Expr) ast.Expr {
	base, args := goIndexParts(node)
	for _, arg := range args {
		if !proof.typeArgumentKnown(arg) {
			return nil
		}
	}
	return base
}

func (proof goValueFacts) typeArgumentKnown(argument ast.Expr) bool {
	if proof.info == nil {
		return false
	}
	argument = ast.Unparen(argument)
	if actual, checked := proof.info.Types[argument]; checked {
		return actual.IsType() && proof.knownType(argument)
	}
	// go/types can stop at an opaque generic base before visiting its arguments.
	switch node := argument.(type) {
	case *ast.Ident:
		return goKnownScopedType(proof.fileScope, node)
	case *ast.StarExpr:
		return proof.typeArgumentKnown(node.X)
	case *ast.ArrayType:
		return node.Len == nil && proof.typeArgumentKnown(node.Elt)
	case *ast.ChanType:
		return proof.typeArgumentKnown(node.Value)
	default:
		return false
	}
}

func goKnownScopedType(file *types.Scope, identifier *ast.Ident) bool {
	name, ok := goScopedBinding(file, identifier).(*types.TypeName)
	if !ok {
		return false
	}
	actual := name.Type()
	if actual == nil || actual.Underlying() == types.Typ[types.Invalid] {
		return false
	}
	if generic, ok := actual.(interface{ TypeParams() *types.TypeParamList }); ok {
		return generic.TypeParams().Len() == 0
	}
	return true
}

func goScopedBinding(file *types.Scope, identifier *ast.Ident) types.Object {
	if file != nil {
		if scope := file.Innermost(identifier.Pos()); scope != nil {
			_, binding := scope.LookupParent(identifier.Name, identifier.Pos())
			return binding
		}
	}
	return nil
}

func goTypeParameterBinding(binding types.Object) bool {
	name, ok := binding.(*types.TypeName)
	if !ok {
		return false
	}
	_, parameter := name.Type().(*types.TypeParam)
	return parameter
}

func goIndexParts(node ast.Expr) (ast.Expr, []ast.Expr) {
	switch node := ast.Unparen(node).(type) {
	case *ast.IndexExpr:
		return node.X, []ast.Expr{node.Index}
	case *ast.IndexListExpr:
		return node.X, node.Indices
	default:
		return nil, nil
	}
}

func (facts goTypeFacts) knownType(node ast.Expr) bool {
	if facts.info == nil {
		return false
	}
	actual := facts.info.TypeOf(node)
	return actual != nil && actual.Underlying() != types.Typ[types.Invalid]
}

func goImportedTypePath(name string) string {
	qualified, proven := strings.CutPrefix(name, goImportedTypePrefix)
	if !proven {
		return ""
	}
	location, _, _ := strings.Cut(qualified, "#")
	return location
}

func goExternalImport(location string, modules map[string]string) bool {
	if location == "" || modules == nil {
		return false
	}
	for _, module := range modules {
		if location == module || strings.HasPrefix(location, module+"/") {
			return false
		}
	}
	return true
}

type goErrorResult uint8

const (
	goErrorResultUnknown goErrorResult = iota
	goErrorResultOther
	goErrorResultProven
)

func classifyGoErrorResult(result types.Type) goErrorResult {
	if result == nil {
		return goErrorResultUnknown
	}
	actual := types.Unalias(result)
	if _, parameter := actual.(*types.TypeParam); parameter || actual.Underlying() == types.Typ[types.Invalid] {
		return goErrorResultUnknown
	}
	if types.Identical(actual, goBuiltinErrorType) {
		return goErrorResultProven
	}
	return goErrorResultOther
}

type goValueBinding struct {
	typ, initializer ast.Expr
	result           int
}

func newGoValueFacts(facts goTypeFacts) goValueFacts {
	return goValueFacts{
		goTypeFacts: facts,
		imports:     map[types.Object]string{}, values: map[types.Object]goValueBinding{},
		aliases: map[types.Object]ast.Expr{}, results: map[types.Object][]ast.Expr{},
	}
}

func (proof goValueFacts) addFile(ctx context.Context, file *ast.File, packageNames map[string]bool) {
	maps.Copy(proof.imports, goImportBindings(file, proof.info, packageNames))
	ast.Inspect(file, func(node ast.Node) bool {
		if ctx.Err() != nil {
			return false
		}
		switch statement := node.(type) {
		case *ast.Field:
			proof.recordFieldValues(statement)
		case *ast.FuncDecl:
			proof.recordResultTypes(statement)
		case *ast.RangeStmt:
			proof.recordRangeValues(statement)
		case *ast.TypeSwitchStmt:
			recordGoTypeSwitchValues(proof, statement)
		case *ast.TypeSpec:
			name := proof.info.Defs[statement.Name]
			if name != nil && statement.Assign.IsValid() {
				proof.aliases[name] = statement.Type
			}
		case *ast.ValueSpec:
			proof.recordImportedValues(statement.Names, statement.Type, statement.Values)
		case *ast.AssignStmt:
			if statement.Tok == token.DEFINE {
				proof.recordImportedAssignment(statement)
			}
		}
		return true
	})
}

func (proof goValueFacts) recordImportedAssignment(statement *ast.AssignStmt) {
	names := make([]*ast.Ident, len(statement.Lhs))
	for i, expression := range statement.Lhs {
		names[i], _ = expression.(*ast.Ident)
	}
	proof.recordImportedValues(names, nil, statement.Rhs)
}

func (proof goValueFacts) recordImportedValues(names []*ast.Ident, typ ast.Expr, init []ast.Expr) {
	for i, name := range names {
		object, ok := proof.info.Defs[name].(*types.Var)
		if !ok || name.Name == "_" {
			continue
		}
		switch {
		case typ != nil:
			proof.values[object] = goValueBinding{typ: typ}
		case len(init) == 1:
			proof.values[object] = goValueBinding{initializer: init[0], result: i}
		case len(init) == len(names):
			proof.values[object] = goValueBinding{initializer: init[i]}
		}
	}
}

func (proof goValueFacts) importedType(node ast.Expr) string {
	for range maxGoBindingDepth {
		switch expression := ast.Unparen(node).(type) {
		case *ast.Ident:
			node = proof.aliases[proof.info.Uses[expression]]
		case *ast.StarExpr:
			node = expression.X
		case *ast.SelectorExpr:
			return proof.importPath(expression.X)
		default:
			node = proof.typeApplicationBase(expression)
		}
		if node == nil {
			break
		}
	}
	return ""
}
