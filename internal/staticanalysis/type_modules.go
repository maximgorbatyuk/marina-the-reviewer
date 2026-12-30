package staticanalysis

import (
	"context"
	"path"
	"strings"
)

type rustTypeModule struct{ root, prefix string }

func rustTypeModules(ctx context.Context, files map[string]analyzedSource) (map[string]rustTypeModule, map[string]bool) {
	type declaration struct{ parent, name string }
	parents := map[string]declaration{}
	unresolved := map[string]bool{}
	for filename, source := range files {
		if ctx.Err() != nil {
			return nil, nil
		}
		if !source.metrics.complete {
			continue
		}
		dir, base := path.Dir(filename), path.Base(filename)
		if base != "lib.rs" && base != "main.rs" && base != "mod.rs" {
			dir = path.Join(dir, strings.TrimSuffix(base, ".rs"))
		}
		for key, kind := range source.metrics.typeAliases {
			name, isModule := strings.CutPrefix(key, "module:")
			if !isModule || kind == "inline" || name == "" {
				continue
			}
			child := ""
			if kind == "external" {
				stem := path.Join(dir, strings.ReplaceAll(name, "::", "/"))
				file, folder := stem+".rs", path.Join(stem, "mod.rs")
				_, fileExists := files[file]
				_, folderExists := files[folder]
				if fileExists != folderExists {
					child = file
					if folderExists {
						child = folder
					}
				}
			} else if relative, redirected := strings.CutPrefix(kind, "path:"); redirected && !strings.Contains(name, "::") && !strings.HasPrefix(relative, "/") {
				candidate := path.Join(path.Dir(filename), relative)
				if _, exists := files[candidate]; exists {
					child = candidate
				}
			}
			if child == "" {
				unresolved[filename] = true
				continue
			}
			if prior, ambiguous := parents[child]; ambiguous {
				unresolved[filename], unresolved[prior.parent] = true, true
				parents[child] = declaration{}
				continue
			}
			parents[child] = declaration{filename, name}
		}
	}
	modules := make(map[string]rustTypeModule, len(files))
	for filename := range files {
		if ctx.Err() != nil {
			return nil, nil
		}
		module := rustTypeModule{root: filename}
		for depth := 0; depth < 64; depth++ {
			edge := parents[module.root]
			if edge.parent == "" {
				modules[filename] = module
				break
			}
			module = rustTypeModule{root: edge.parent, prefix: rustJoined(edge.name, module.prefix)}
		}
		if _, linked := modules[filename]; !linked {
			unresolved[filename] = true
		}
	}
	limits := map[string]bool{}
	for filename := range unresolved {
		if root := modules[filename].root; root != "" {
			limits[root] = true
		} else {
			limits[filename] = true
		}
	}
	return modules, limits
}

func rustJoined(prefix, name string) string {
	if prefix == "" {
		return name
	}
	if name == "" {
		return prefix
	}
	return prefix + "::" + name
}

func rustEnclosing(name string) string {
	if i := strings.LastIndex(name, "::"); i >= 0 {
		return name[:i]
	}
	return ""
}

func rustScopedType(module, name string) string {
	if absolute, ok := strings.CutPrefix(name, "crate::"); ok {
		return absolute
	}
	if local, ok := strings.CutPrefix(name, "self::"); ok {
		return rustJoined(module, local)
	}
	for parent, ok := strings.CutPrefix(name, "super::"); ok; parent, ok = strings.CutPrefix(name, "super::") {
		if module == "" {
			return "\x00" + name
		}
		module, name = rustEnclosing(module), parent
	}
	return rustJoined(module, name)
}
