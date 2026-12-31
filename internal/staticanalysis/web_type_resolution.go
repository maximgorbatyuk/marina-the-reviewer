package staticanalysis

import (
	"encoding/json"
	"path"
	"slices"
	"strings"
)

func (index *typeSourceIndex) indexWebGlobals() {
	index.webGlobals = map[typeIdentity]typeIdentity{}
	for _, file := range index.files {
		if !file.metrics.complete || file.metrics.webModule || file.language != TypeScript ||
			strings.HasSuffix(file.path, ".mts") || strings.HasSuffix(file.path, ".cts") {
			continue
		}
		dir, config, ok := index.webProject.tsConfig(file.path)
		if !ok || strings.EqualFold(config.Options.ModuleDetection, "force") {
			continue
		}
		for key, name := range file.metrics.typeAliases {
			if !strings.HasPrefix(key, "local:") || strings.Contains(name, ".") {
				continue
			}
			global := typeIdentity{dir, name}
			local := typeIdentity{file.path, name}
			if old, exists := index.webGlobals[global]; exists && old != local {
				local = typeIdentity{}
			}
			index.webGlobals[global] = local
		}
	}
}

func (index typeSourceIndex) resolveWebType(source analyzedSource, name string) (typeIdentity, bool, bool) {
	if source.metrics.typeAliases["local:"+name] != "" {
		return typeIdentity{source.path, name}, true, true
	}
	dir, config, ok := index.webProject.tsConfig(source.path)
	if !ok {
		return typeIdentity{}, false, false
	}
	if id, found := index.webGlobals[typeIdentity{dir, name}]; found {
		return id, id.name != "", true
	}
	if tsLibraryType(name, config) {
		return typeIdentity{"typescript:lib", name}, true, true
	}
	return typeIdentity{}, false, false
}

func tsLibraryType(name string, config webTSConfig) bool {
	if config.Options.NoLib {
		return false
	}
	lib := config.Options.Lib
	level := func(name string) bool {
		name = strings.ToLower(name)
		return name == "es6" || name == "esnext" || len(name) == len("es2015") && name >= "es2015" && name <= "es2099"
	}
	es5 := lib == nil || slices.ContainsFunc(lib, func(name string) bool {
		return strings.EqualFold(name, "es5") || level(name)
	})
	es2015 := slices.ContainsFunc(lib, level) || lib == nil && level(config.Options.Target)
	switch name {
	case "Pick", "Partial", "Readonly", "Record", "Required", "Omit", "Extract", "Exclude", "NonNullable",
		"Array", "ReadonlyArray", "String", "Number", "Boolean", "Function", "Object", "Date", "Error", "RegExp", "PromiseLike":
		return es5
	case "Promise":
		return es5 || slices.ContainsFunc(lib, func(name string) bool { return strings.EqualFold(name, "es2015.promise") })
	case "Map", "Set", "WeakMap", "WeakSet":
		return es2015 || slices.ContainsFunc(lib, func(name string) bool { return strings.EqualFold(name, "es2015.collection") })
	}
	return false
}

func (index typeSourceIndex) resolveWebModule(source analyzedSource, module string) (analyzedSource, bool) {
	if strings.HasPrefix(module, "./") || strings.HasPrefix(module, "../") {
		return index.importedFile(path.Join(path.Dir(source.path), module))
	}
	dir, config, ok := index.webProject.tsConfig(source.path)
	if !ok || index.language != TypeScript || module == "" {
		return analyzedSource{}, false
	}
	root := dir
	if config.Options.BaseURL != nil {
		root = path.Join(root, *config.Options.BaseURL)
	}
	targets, wildcard, selected := webMappedPaths(config.Options.Paths, module)
	if !selected && config.Options.BaseURL != nil {
		targets = []string{module}
	}
	var match analyzedSource
	for _, target := range targets {
		filename := path.Join(root, strings.ReplaceAll(target, "*", wildcard))
		if strings.HasPrefix(filename, "../") || filename == ".." || path.IsAbs(filename) {
			continue
		}
		if file, exists := index.importedFile(filename); exists {
			if match.path != "" && match.path != file.path {
				return analyzedSource{}, false
			}
			match = file
		}
	}
	if match.path == "" && !selected {
		return index.resolvePinnedWebPackage(source, module)
	}
	return match, match.path != ""
}

func (index typeSourceIndex) resolvePinnedWebPackage(source analyzedSource, module string) (analyzedSource, bool) {
	segments := strings.Split(module, "/")
	rootParts := 1
	if strings.HasPrefix(module, "@") {
		rootParts = 2
	}
	if len(segments) < rootParts || slices.ContainsFunc(segments, func(segment string) bool {
		return segment == "" || segment == "." || segment == ".." || coverageDependencyName(segment) == ""
	}) {
		return analyzedSource{}, false
	}
	moduleRoot := strings.Join(segments[:rootParts], "/")
	subpath := strings.Join(segments[rootParts:], "/")
	for dir := path.Dir(source.path); ; dir = path.Dir(dir) {
		root := path.Join(dir, "node_modules", moduleRoot)
		if raw, found := index.webProject.configs[path.Join(root, "package.json")]; found {
			if target := pinnedPackageTypeEntry(raw, moduleRoot, subpath); target != "" {
				if file, ok := index.importedFile(path.Join(root, target)); ok && file.language == TypeScript {
					return file, true
				}
			}
			return analyzedSource{}, false
		}
		if dir == "." || dir == "/" {
			return analyzedSource{}, false
		}
	}
}

func pinnedPackageTypeEntry(raw json.RawMessage, name, subpath string) string {
	var meta struct {
		Name         string          `json:"name"`
		Types        string          `json:"types"`
		Typings      string          `json:"typings"`
		Exports      json.RawMessage `json:"exports"`
		TypeVersions json.RawMessage `json:"typesVersions"`
	}
	if json.Unmarshal(raw, &meta) != nil || meta.Name != name || meta.TypeVersions != nil {
		return ""
	}
	target := meta.Types
	if target == "" {
		target = meta.Typings
	}
	if meta.Types != "" && meta.Typings != "" && meta.Types != meta.Typings {
		return ""
	}
	if meta.Exports != nil {
		entry := "."
		if subpath != "" {
			entry = "./" + subpath
		}
		var exports map[string]json.RawMessage
		if json.Unmarshal(meta.Exports, &exports) != nil {
			return ""
		}
		var conditions map[string]json.RawMessage
		selected := meta.Exports
		switch {
		case exports[entry] != nil:
			selected = exports[entry]
			if json.Unmarshal(selected, &conditions) != nil {
				return ""
			}
		case entry == ".":
			conditions = exports
		default:
			return ""
		}
		decoder := json.NewDecoder(strings.NewReader(string(selected)))
		_, _ = decoder.Token()
		first, err := decoder.Token()
		if err != nil || first != "types" {
			return ""
		}
		var exportedType string
		if json.Unmarshal(conditions["types"], &exportedType) != nil ||
			entry == "." && target != "" && path.Clean(target) != path.Clean(exportedType) {
			return ""
		}
		// Runtime import and require entries are independent of this selected type entry.
		for condition := range conditions {
			switch condition {
			case "types", "import", "require", "default":
			default:
				return ""
			}
		}
		target = exportedType
	} else if subpath != "" {
		return ""
	}
	clean := path.Clean(target)
	if path.IsAbs(clean) || strings.HasPrefix(clean, "../") || strings.ContainsAny(clean, "\\*") ||
		!strings.HasSuffix(clean, ".d.ts") && !strings.HasSuffix(clean, ".d.mts") && !strings.HasSuffix(clean, ".d.cts") {
		return ""
	}
	return clean
}

func webMappedPaths(paths map[string][]string, module string) ([]string, string, bool) {
	if exact, ok := paths[module]; ok {
		return exact, "", true
	}
	var targets []string
	size, capture, competing := -1, "", false
	for pattern, replacements := range paths {
		prefix, suffix, wildcard := strings.Cut(pattern, "*")
		if !wildcard || strings.Contains(suffix, "*") || len(prefix) < size {
			continue
		}
		rest, matchPrefix := strings.CutPrefix(module, prefix)
		candidate, matchSuffix := strings.CutSuffix(rest, suffix)
		if !matchPrefix || !matchSuffix {
			continue
		}
		competing = len(prefix) == size
		size, capture, targets = len(prefix), candidate, replacements
	}
	if competing {
		return nil, "", true
	}
	return targets, capture, size >= 0
}
