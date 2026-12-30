package staticanalysis

import (
	"context"
	"go/ast"
	"go/build/constraint"
	"go/token"
	"go/types"
	"path"
	"slices"
	"strconv"
	"strings"
)

func goConstrainedSource(filename, preamble string) bool {
	stem := strings.TrimSuffix(strings.TrimSuffix(path.Base(filename), ".go"), "_test")
	if _, suffix, ok := strings.Cut(stem, "_"); ok {
		parts := strings.Split(suffix, "_")
		last := parts[len(parts)-1]
		if slices.Contains([]string{"aix", "android", "darwin", "dragonfly", "freebsd", "hurd", "illumos", "ios", "js", "linux", "netbsd", "openbsd", "plan9", "solaris", "wasip1", "windows", "zos",
			"386", "amd64", "arm", "arm64", "loong64", "mips", "mips64", "mips64le", "mipsle", "ppc64", "ppc64le", "riscv64", "s390x", "wasm"}, last) {
			return true
		}
	}
	block := false
	for line := range strings.SplitSeq(preamble, "\n") {
		line = strings.TrimSpace(line)
		if block {
			block = !strings.Contains(line, "*/")
			continue
		}
		if strings.HasPrefix(line, "/*") {
			block = !strings.Contains(line[2:], "*/")
			continue
		}
		if constraint.IsGoBuild(line) || constraint.IsPlusBuild(line) {
			return true
		}
	}
	return false
}

func goTypeParts(
	ctx context.Context, physical *token.File, file *ast.File, proof goErrorProof,
) ([]typePart, map[string]string) {
	aliases := goTypeImportAliases(file)
	var parts []typePart
	for _, declaration := range file.Decls {
		if ctx.Err() != nil {
			break
		}
		switch node := declaration.(type) {
		case *ast.GenDecl:
			parts = append(parts, goDeclaredTypeParts(ctx, physical, node, proof, aliases)...)
		case *ast.FuncDecl:
			if part := goTypeExtensionPart(ctx, physical, node, proof); part.name != "" {
				parts = append(parts, part)
			}
		}
	}
	return parts, aliases
}

func goDeclaredTypeParts(
	ctx context.Context, physical *token.File, node *ast.GenDecl, proof goErrorProof, aliases map[string]string,
) []typePart {
	var parts []typePart
	for _, spec := range node.Specs {
		typ, ok := spec.(*ast.TypeSpec)
		if !ok {
			continue
		}
		if !typ.Assign.IsValid() {
			parts = append(parts, goTypeDeclarationPart(ctx, physical, typ, proof))
			continue
		}
		recordGoTypeAlias(typ, proof, aliases)
	}
	return parts
}

func recordGoTypeAlias(typ *ast.TypeSpec, proof goErrorProof, aliases map[string]string) {
	name := typ.Name.Name
	switch ast.Unparen(typ.Type).(type) {
	case *ast.StarExpr, *ast.ArrayType, *ast.MapType, *ast.FuncType, *ast.ChanType, *ast.StructType, *ast.InterfaceType:
		// The nominal target of a pointer remains available to the structural rules.
		aliases[goCompoundTypeAlias+name] = goCompoundTypeAlias
	}
	if target := proof.typeReference(typ.Type); target != "" {
		aliases[name] = target
	}
}

func goTypeImportAliases(file *ast.File) map[string]string {
	aliases := map[string]string{}
	for _, imported := range file.Imports {
		location, err := strconv.Unquote(imported.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(location)
		if imported.Name != nil {
			name = imported.Name.Name
		}
		if name != "_" && name != "." {
			aliases[name] = location + "#"
		}
	}
	return aliases
}

func goTypeDeclarationPart(
	ctx context.Context, physical *token.File, typ *ast.TypeSpec, proof goErrorProof,
) typePart {
	part := typePart{name: typ.Name.Name, start: physical.Offset(typ.Pos()), end: physical.Offset(typ.End())}
	switch body := ast.Unparen(typ.Type).(type) {
	case *ast.StructType:
		for _, field := range body.Fields.List {
			part.fields += max(1, len(field.Names))
		}
		part.dependencies = goTypeDependencies(body.Fields, proof)
	case *ast.InterfaceType:
		for _, field := range body.Methods.List {
			for _, name := range field.Names {
				part.methods = append(part.methods, name.Name)
			}
		}
	}
	part.references = goReferencedTypes(ctx, typ.Type, proof, false)
	return part
}

func goTypeExtensionPart(
	ctx context.Context, physical *token.File, node *ast.FuncDecl, proof goErrorProof,
) typePart {
	owner := goMetricReceiver(node.Recv)
	name := owner
	if name == "" {
		name = goConstructorType(node)
	}
	if name == "" {
		return typePart{}
	}
	part := typePart{name: name, extension: true, start: physical.Offset(node.Pos()), end: physical.Offset(node.End())}
	if owner != "" {
		part.methods = []string{node.Name.Name}
	} else {
		part.dependencies = goTypeDependencies(node.Type.Params, proof)
	}
	part.references = goReferencedTypes(ctx, node.Type, proof, false)
	if node.Body != nil {
		references, pending := goBodyTypeReferences(ctx, node.Body, proof)
		part.references = append(part.references, references...)
		part.goAllocationTypes = pending
		if proof.info == nil {
			part.reasons = map[RuleID]string{MaxReferencedTypes: goSemanticBudgetLimit}
		}
	}
	return part
}

func goTypeDependencies(fields *ast.FieldList, proof goErrorProof) []string {
	if fields == nil {
		return nil
	}
	var dependencies []string
	for _, field := range fields.List {
		if name := proof.typeReference(field.Type); name != "" {
			dependencies = append(dependencies, name)
		}
	}
	return dependencies
}

func goConstructorType(node *ast.FuncDecl) string {
	if node.Type.Results == nil {
		return ""
	}
	for _, result := range node.Type.Results.List {
		target := goNominalType(result.Type)
		if target != "" && node.Name.Name == "New"+target {
			return target
		}
	}
	return ""
}

type goAllocationType struct{ builtin, name string }

func goBodyTypeReferences(ctx context.Context, body *ast.BlockStmt, proof goErrorProof) ([]string, []goAllocationType) {
	info := proof.info
	var refs []string
	var pending []goAllocationType
	ast.Inspect(body, func(node ast.Node) bool {
		if ctx.Err() != nil {
			return false
		}
		var explicit ast.Expr
		switch node := node.(type) {
		case *ast.ValueSpec:
			explicit = node.Type
		case *ast.CompositeLit:
			explicit = node.Type
		case *ast.TypeAssertExpr:
			explicit = node.Type
		case *ast.TypeSpec:
			explicit = node.Type
		case *ast.CallExpr:
			var candidate goAllocationType
			explicit, candidate = goAllocationArgument(node, proof)
			if candidate.name != "" {
				pending = append(pending, candidate)
			}
		case *ast.Ident:
			if name := goUsedTypeName(info, node); name != "" {
				refs = append(refs, name)
			}
		case *ast.SelectorExpr:
			if info != nil && info.Types[node].IsType() {
				refs = append(refs, proof.typeReference(node))
				return false
			}
		}
		refs = append(refs, goReferencedTypes(ctx, explicit, proof, true)...)
		return true
	})
	return refs, pending
}

const goLocalTypePrefix = "\x00go-local:"

func goUsedTypeName(info *types.Info, ident *ast.Ident) string {
	if info == nil {
		return ""
	}
	name, ok := info.Uses[ident].(*types.TypeName)
	if !ok {
		return ""
	}
	if _, parameter := name.Type().(*types.TypeParam); parameter {
		return ""
	}
	if name.Pkg() == nil || name.Parent() == name.Pkg().Scope() {
		return name.Name()
	}
	if name.IsAlias() {
		// The alias declaration's right-hand side supplies its references.
		return ""
	}
	return goLocalTypePrefix + strconv.Itoa(int(name.Pos())) + ":" + name.Name()
}

func goAllocationArgument(call *ast.CallExpr, proof goErrorProof) (ast.Expr, goAllocationType) {
	info := proof.info
	if info == nil || len(call.Args) == 0 {
		return nil, goAllocationType{}
	}
	builtin, ok := ast.Unparen(call.Fun).(*ast.Ident)
	if !ok || builtin.Name != "new" && builtin.Name != "make" || info.Uses[builtin] != types.Universe.Lookup(builtin.Name) {
		return nil, goAllocationType{}
	}
	argument := ast.Unparen(call.Args[0])
	switch argument := argument.(type) {
	case *ast.Ident:
		if info.Uses[argument] == nil {
			// Other files can establish whether an unresolved package name denotes a type.
			return nil, goAllocationType{builtin.Name, argument.Name}
		}
	case *ast.SelectorExpr:
		if base, ok := argument.X.(*ast.Ident); ok {
			if _, imported := info.Uses[base].(*types.PkgName); imported {
				return nil, goAllocationType{builtin.Name, proof.typeReference(argument)}
			}
		}
	case *ast.ArrayType, *ast.MapType, *ast.ChanType, *ast.StructType, *ast.InterfaceType, *ast.FuncType:
		return argument, goAllocationType{}
	}
	return nil, goAllocationType{}
}

func goNominalType(expression ast.Expr) string {
	if expression == nil {
		return ""
	}
	for {
		switch expr := ast.Unparen(expression).(type) {
		case *ast.Ident:
			return expr.Name
		case *ast.SelectorExpr:
			if prefix, ok := expr.X.(*ast.Ident); ok {
				return prefix.Name + "." + expr.Sel.Name
			}
			return ""
		case *ast.StarExpr:
			expression = expr.X
		case *ast.IndexExpr:
			expression = expr.X
		case *ast.IndexListExpr:
			expression = expr.X
		default:
			return ""
		}
	}
}

func goReferencedTypes(ctx context.Context, expression ast.Expr, proof goErrorProof, useBindings bool) []string {
	info := proof.info
	var refs []string
	if expression == nil {
		return nil
	}
	ast.Inspect(expression, func(node ast.Node) bool {
		if ctx.Err() != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.Ident:
			if goReferenceIsTypeParameter(proof, node) {
				return false
			}
			if !useBindings || info == nil || info.Uses[node] == nil {
				refs = append(refs, node.Name)
			} else if name := goUsedTypeName(info, node); name != "" {
				refs = append(refs, name)
			}
		case *ast.SelectorExpr:
			refs = append(refs, proof.typeReference(node))
			return false
		case *ast.IndexExpr:
			refs = append(refs, proof.typeReference(node))
			refs = append(refs, goReferencedTypes(ctx, node.Index, proof, useBindings)...)
			return false
		case *ast.IndexListExpr:
			refs = append(refs, proof.typeReference(node))
			for _, argument := range node.Indices {
				refs = append(refs, goReferencedTypes(ctx, argument, proof, useBindings)...)
			}
			return false
		case *ast.Field:
			refs = append(refs, goReferencedTypes(ctx, node.Type, proof, useBindings)...)
			return false
		case *ast.ArrayType:
			refs = append(refs, goReferencedTypes(ctx, node.Elt, proof, useBindings)...)
			return false
		}
		return true
	})
	return refs
}

func goReferenceIsTypeParameter(proof goErrorProof, identifier *ast.Ident) bool {
	if proof.info != nil {
		if binding := proof.info.Uses[identifier]; binding != nil {
			return goTypeParameterBinding(binding)
		}
	}
	return goTypeParameterBinding(goScopedBinding(proof.fileScope, identifier))
}

func (index typeSourceIndex) unresolvedGoReference(source analyzedSource, name string) string {
	for range maxGoBindingDepth {
		if goExternalImport(goImportedTypePath(name), index.goModules) {
			return externalGoReference
		}
		alias, found := index.goAliases[typeIdentity{index.scope(source), name}]
		if !found || alias.target == "" || alias.target == name {
			break
		}
		source, name = index.files[alias.path], alias.target
	}
	return unresolvedReference
}
