package staticanalysis

import (
	"context"
	"go/ast"
	"go/build/constraint"
	"go/token"
	"maps"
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

func goTypeParts(ctx context.Context, physical *token.File, file *ast.File) ([]typePart, map[string]string) {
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
	var parts []typePart
	for _, declaration := range file.Decls {
		if ctx.Err() != nil {
			break
		}
		switch node := declaration.(type) {
		case *ast.GenDecl:
			for _, spec := range node.Specs {
				typ, ok := spec.(*ast.TypeSpec)
				if !ok {
					continue
				}
				if typ.Assign.IsValid() {
					if target := goNominalType(typ.Type); target != "" {
						aliases[typ.Name.Name] = target
					}
					continue
				}
				part := typePart{name: typ.Name.Name, start: physical.Offset(typ.Pos()), end: physical.Offset(typ.End())}
				switch body := ast.Unparen(typ.Type).(type) {
				case *ast.StructType:
					for _, field := range body.Fields.List {
						part.fields += max(1, len(field.Names))
						if dependency := goNominalType(field.Type); dependency != "" {
							part.dependencies = append(part.dependencies, dependency)
						}
					}
				case *ast.InterfaceType:
					for _, field := range body.Methods.List {
						for _, name := range field.Names {
							part.methods = append(part.methods, name.Name)
						}
					}
				}
				part.references = goReferencedTypes(ctx, typ.Type)
				parts = append(parts, part)
			}
		case *ast.FuncDecl:
			owner := goMetricReceiver(node.Recv)
			name := owner
			if name == "" && node.Type.Results != nil {
				for _, result := range node.Type.Results.List {
					target := goNominalType(result.Type)
					if target != "" && node.Name.Name == "New"+target {
						name = target
						break
					}
				}
			}
			if name == "" {
				continue
			}
			part := typePart{name: name, extension: true, start: physical.Offset(node.Pos()), end: physical.Offset(node.End())}
			if owner != "" {
				part.methods = []string{node.Name.Name}
			} else if node.Type.Params != nil {
				for _, field := range node.Type.Params.List {
					if dependency := goNominalType(field.Type); dependency != "" {
						part.dependencies = append(part.dependencies, dependency)
					}
				}
			}
			part.references = goReferencedTypes(ctx, node.Type)
			if node.Body != nil {
				ast.Inspect(node.Body, func(inner ast.Node) bool {
					if ctx.Err() != nil {
						return false
					}
					var expression ast.Expr
					switch value := inner.(type) {
					case *ast.ValueSpec:
						expression = value.Type
					case *ast.CompositeLit:
						expression = value.Type
					case *ast.TypeAssertExpr:
						expression = value.Type
					case *ast.TypeSpec:
						expression = value.Type
					}
					part.references = append(part.references, goReferencedTypes(ctx, expression)...)
					return true
				})
			}
			parts = append(parts, part)
		}
	}
	return parts, aliases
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

func goReferencedTypes(ctx context.Context, expression ast.Expr) []string {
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
			refs = append(refs, node.Name)
		case *ast.SelectorExpr:
			refs = append(refs, goNominalType(node))
			return false
		case *ast.Field:
			refs = append(refs, goReferencedTypes(ctx, node.Type)...)
			return false
		case *ast.ArrayType:
			refs = append(refs, goReferencedTypes(ctx, node.Elt)...)
			return false
		}
		return true
	})
	return refs
}

type goBooleanParameter struct {
	name     string
	count    int
	shadowed bool
}

func goBooleanParameters(typ *ast.FuncType, node ast.Node) []goBooleanParameter {
	if typ.Params == nil {
		return nil
	}
	shadow := map[string]bool{}
	if typ.TypeParams != nil {
		for _, field := range typ.TypeParams.List {
			for _, name := range field.Names {
				shadow[name.Name] = true
			}
		}
	}
	if declaration, ok := node.(*ast.FuncDecl); ok && declaration.Recv != nil && len(declaration.Recv.List) > 0 {
		receiver := ast.Unparen(declaration.Recv.List[0].Type)
		if pointer, ok := receiver.(*ast.StarExpr); ok {
			receiver = ast.Unparen(pointer.X)
		}
		var arguments []ast.Expr
		switch indexed := receiver.(type) {
		case *ast.IndexExpr:
			arguments = []ast.Expr{indexed.Index}
		case *ast.IndexListExpr:
			arguments = indexed.Indices
		}
		for _, argument := range arguments {
			if identifier, ok := argument.(*ast.Ident); ok {
				shadow[identifier.Name] = true
			}
		}
	}
	var parameters []goBooleanParameter
	for _, field := range typ.Params.List {
		switch fieldType := ast.Unparen(field.Type).(type) {
		case *ast.Ident, *ast.SelectorExpr:
			name := goNominalType(fieldType)
			parameters = append(parameters, goBooleanParameter{name, max(1, len(field.Names)), shadow[name]})
		}
	}
	return parameters
}

func resolveGoBooleanParameters(ctx context.Context, sources []analyzedSource) {
	type packageTypes struct {
		names   map[string]bool
		aliases map[string]string
	}
	packages := map[string]*packageTypes{}
	for _, source := range sources {
		if ctx.Err() != nil {
			return
		}
		key := path.Dir(source.path) + "#" + source.metrics.packageName
		group := packages[key]
		if group == nil {
			group = &packageTypes{names: map[string]bool{}, aliases: map[string]string{}}
			packages[key] = group
		}
		for _, part := range source.metrics.types {
			if !part.extension {
				group.names[part.name] = true
			}
		}
		for name, target := range source.metrics.typeAliases {
			if !strings.HasSuffix(target, "#") {
				if prior, exists := group.aliases[name]; exists && prior != target {
					target = "?"
				}
				group.aliases[name] = target
			}
		}
	}
	for i := range sources {
		if ctx.Err() != nil {
			return
		}
		source := &sources[i]
		group := packages[path.Dir(source.path)+"#"+source.metrics.packageName]
		source.metrics.functions = slices.Clone(source.metrics.functions)
		for j := range source.metrics.functions {
			function := &source.metrics.functions[j]
			count, unknown := 0, 0
			for _, parameter := range function.goBooleanParams {
				name := parameter.name
				for depth := 0; depth < 24 && group.aliases[name] != ""; depth++ {
					name = group.aliases[name]
				}
				if parameter.shadowed || !group.names[name] && !typeScalar(Go, name) {
					unknown += parameter.count
				} else if name == "bool" && !group.names[name] {
					count += parameter.count
				}
			}
			function.values = maps.Clone(function.values)
			function.values[MaxBooleanParameters], function.booleanUnknown = count, unknown
		}
	}
}
