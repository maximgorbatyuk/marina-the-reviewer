package staticanalysis

import (
	"context"
	"maps"
	"path"
	"slices"
	"strings"
)

func (index typeSourceIndex) resolve(source analyzedSource, owner, name string, depth int) (typeIdentity, bool) {
	if depth >= 24 || name == "" {
		return typeIdentity{}, false
	}
	if local := strings.TrimPrefix(name, goLocalTypePrefix); local != name {
		return typeIdentity{source.path, local}, true
	}
	if module, exported, ok := strings.Cut(name, "#"); ok {
		return index.resolveImported(source, module, exported, depth)
	}
	scope := index.scope(source)
	if index.language == Rust {
		return index.resolveRust(source, owner, name, depth)
	}
	if id, found := index.findNested(scope, owner, name); found {
		return id, true
	}
	if alias := source.metrics.typeAliases[name]; alias != "" && alias != name {
		return index.resolve(source, owner, alias, depth+1)
	}
	binding, found := index.goAliases[typeIdentity{scope, name}]
	if !found {
		binding, found = index.globalAlias(scope, name)
	}
	if found {
		if binding.target == "" || binding.target == name {
			return typeIdentity{}, false
		}
		return index.resolve(index.files[binding.path], "", binding.target, depth+1)
	}
	return index.resolveQualified(source, owner, name, depth)
}

func (index typeSourceIndex) findNested(scope, owner, name string) (typeIdentity, bool) {
	for current := owner; current != ""; {
		if id, found := index.find(scope, current+"."+name); found {
			return id, true
		}
		at := strings.LastIndexByte(current, '.')
		if at < 0 {
			break
		}
		current = current[:at]
	}
	return index.find(scope, name)
}

func (index typeSourceIndex) resolveImported(source analyzedSource, module, exported string,
	depth int) (typeIdentity, bool) {
	if index.language == Go {
		return index.resolveGoImported(source, module, exported, depth)
	}
	if (index.language != JavaScript && index.language != TypeScript) || !strings.HasPrefix(module, ".") {
		return typeIdentity{}, false
	}
	filename := path.Join(path.Dir(source.path), module)
	target, found := index.importedFile(filename)
	if !found {
		return typeIdentity{}, false
	}
	actual := target.metrics.typeAliases["export:"+exported]
	return index.resolve(target, "", actual, depth+1)
}

func (index typeSourceIndex) resolveGoImported(
	source analyzedSource, module, exported string, depth int,
) (typeIdentity, bool) {
	module = strings.TrimPrefix(module, goImportedTypePrefix)
	key := goModuleImport{index.goModuleRoots.moduleRoot(path.Dir(source.path)), module}
	scope := index.goImports[key]
	if scope == "" {
		return typeIdentity{}, false
	}
	if id, found := index.find(scope, exported); found && index.types[id].hasImportableGoDeclaration(index.files) {
		return id, true
	}
	alias, found := index.goAliases[typeIdentity{scope, exported}]
	target := index.files[alias.path]
	if !found || goTestSource(alias.path) || target.metrics.goConstrained {
		return typeIdentity{}, false
	}
	return index.resolve(target, "", alias.target, depth+1)
}

func (group indexedType) hasImportableGoDeclaration(files map[string]analyzedSource) bool {
	return slices.ContainsFunc(group.parts, func(part typeLocation) bool {
		return !part.extension && !goTestSource(part.file) && !files[part.file].metrics.goConstrained
	})
}

func (index typeSourceIndex) resolveRust(source analyzedSource, owner, name string, depth int) (typeIdentity, bool) {
	scope := index.scope(source)
	if primitive := strings.TrimPrefix(name, rustPrimitivePrefix); primitive != name {
		return typeIdentity{}, typeScalar(Rust, primitive)
	}
	if !strings.Contains(name, "::") && owner != "" {
		if id, found := index.find(scope, rustJoined(rustEnclosing(owner), name)); found {
			return id, true
		}
	}
	canonical := rustScopedType(index.rustModules[source.path].prefix, name)
	if id, found := index.find(scope, canonical); found {
		return id, true
	}
	if alias := source.metrics.typeAliases[name]; alias != "" && alias != name {
		return index.resolve(source, owner, alias, depth+1)
	}
	if alias, found := index.rustAliases[typeIdentity{scope, canonical}]; found && alias.target != canonical {
		return index.resolve(index.files[alias.path], canonical, alias.target, depth+1)
	}
	return typeIdentity{}, typeScalar(Rust, name)
}

func (index typeSourceIndex) resolveQualified(source analyzedSource, owner, name string,
	depth int) (typeIdentity, bool) {
	if prefix, suffix, qualified := strings.Cut(name, "."); qualified {
		if alias := source.metrics.typeAliases[prefix]; alias != "" && alias != prefix {
			separator := "."
			if strings.HasSuffix(alias, "#") {
				separator = ""
			}
			return index.resolve(source, owner, alias+separator+suffix, depth+1)
		}
	}

	if (index.language == Java || index.language == CSharp) && !strings.Contains(name, ".") {
		return index.resolveNamespace(source, name)
	}
	return typeIdentity{}, typeScalar(index.language, name)
}

func (index typeSourceIndex) resolveNamespace(source analyzedSource, name string) (typeIdentity, bool) {
	scope := index.scope(source)
	if index.language == Java && source.metrics.packageName != "" {
		if id, found := index.find(scope, source.metrics.packageName+"."+name); found {
			return id, true
		}
	}

	var candidate typeIdentity
	for key, namespace := range source.metrics.typeAliases {
		if !strings.HasPrefix(key, "namespace:") {
			continue
		}
		id, found := index.find(scope, namespace+"."+name)
		if !found {
			continue
		}
		if candidate.name != "" && candidate != id {
			return typeIdentity{}, false
		}
		candidate = id
	}
	if candidate.name != "" {
		return candidate, true
	}

	return typeIdentity{}, typeScalar(index.language, name)
}

func (index typeSourceIndex) globalAlias(scope, name string) (typeAliasBinding, bool) {
	if alias, found := index.globalAliases[typeIdentity{scope, name}]; found {
		return alias, true
	}
	if prefix, remainder, qualified := strings.Cut(name, "."); qualified {
		if alias, found := index.globalAliases[typeIdentity{scope, prefix}]; found {
			if alias.target != "" {
				alias.target += "." + remainder
			}
			return alias, true
		}
	}
	return typeAliasBinding{}, false
}

func (index typeSourceIndex) booleanType(source analyzedSource, owner, name string, depth int) (bool, bool) {
	if depth >= 24 || name == "" {
		return false, false
	}
	switch index.language {
	case CSharp:
		if name == "System.Boolean" || name == boolKeyword {
			return true, true
		}
	case Rust:
		return resolveRustBoolean(index, source, owner, name, depth)
	case TypeScript:
		return resolveTSBoolean(index, source, owner, name, depth)
	}
	return resolveBooleanAlias(index, source, owner, name, depth)
}

func resolveTSBoolean(index typeSourceIndex, source analyzedSource, owner, name string, depth int) (bool, bool) {
	if name == booleanKeyword {
		return true, true
	}
	if name == "any" || name == tsUnknownType {
		return false, false
	}
	if module, exported, ok := strings.Cut(name, "#"); ok && strings.HasPrefix(module, ".") {
		target, found := index.importedFile(path.Join(path.Dir(source.path), module))
		if !found {
			return false, false
		}
		return index.booleanType(target, "", target.metrics.typeAliases["export:"+exported], depth+1)
	}
	return resolveBooleanAlias(index, source, owner, name, depth)
}

func resolveRustBoolean(index typeSourceIndex, source analyzedSource, owner, name string, depth int) (bool, bool) {
	if primitive, ok := strings.CutPrefix(name, rustPrimitivePrefix); ok {
		return primitive == boolKeyword, typeScalar(Rust, primitive)
	}
	scope := index.scope(source)
	module := index.rustModules[source.path].prefix
	if inherited := rustEnclosing(owner); inherited != "" && !strings.Contains(name, "::") {
		module = inherited
	}
	canonical := rustScopedType(module, name)
	if _, found := index.find(scope, canonical); found {
		return false, true
	}
	if alias, found := index.rustAliases[typeIdentity{scope, canonical}]; found {
		return index.booleanType(index.files[alias.path], canonical, alias.target, depth+1)
	}
	return name == boolKeyword, typeScalar(Rust, name)
}

func resolveBooleanAlias(index typeSourceIndex, source analyzedSource, owner, name string, depth int) (bool, bool) {
	if id, known := index.resolve(source, owner, name, depth); known && id.name != "" {
		return false, true
	}
	if alias := source.metrics.typeAliases[name]; alias != "" && alias != name {
		return index.booleanType(source, owner, alias, depth+1)
	}
	if alias, found := index.globalAlias(index.scope(source), name); found && alias.target != name {
		return index.booleanType(index.files[alias.path], "", alias.target, depth+1)
	}
	return false, typeScalar(index.language, name)
}

func (index typeSourceIndex) resolveBooleanReferences(ctx context.Context, sources []analyzedSource) {
	for i := range sources {
		if ctx.Err() != nil {
			return
		}
		source := &sources[i]
		if !slices.ContainsFunc(source.metrics.functions, func(function functionMetrics) bool { return len(function.booleanReferences) != 0 }) {
			continue
		}
		source.metrics.functions = slices.Clone(source.metrics.functions)
		for j := range source.metrics.functions {
			function := &source.metrics.functions[j]
			additional := 0
			for _, reference := range function.booleanReferences {
				if boolean, known := index.booleanType(*source, function.owner, reference.name, 0); known {
					function.booleanUnknown -= reference.count
					if boolean {
						additional += reference.count
					}
				}
			}
			if additional != 0 {
				function.values = maps.Clone(function.values)
				function.values[MaxBooleanParameters] += additional
			}
		}
	}
}

func (index typeSourceIndex) find(scope, name string) (typeIdentity, bool) {
	id := typeIdentity{scope, name}
	if canonical := index.javaNames[id]; canonical.name != "" {
		id = canonical
	}
	if group := index.types[id]; group != nil && group.declarations != 0 && (group.declarations == 1 || group.allPartial) {
		return id, true
	}
	return typeIdentity{}, false
}

func (index typeSourceIndex) importedFile(filename string) (analyzedSource, bool) {
	if file, ok := index.files[filename]; ok && file.metrics.complete {
		return file, true
	}
	var target analyzedSource
	for _, suffix := range []string{".ts", ".d.ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".mjs", ".cjs"} {
		for _, candidate := range []string{filename + suffix, filename + "/index" + suffix} {
			if entry, exists := index.files[candidate]; exists && entry.metrics.complete {
				if target.path != "" {
					return analyzedSource{}, false
				}
				target = entry
			}
		}
	}
	return target, target.path != ""
}
