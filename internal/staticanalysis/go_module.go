package staticanalysis

import (
	"path"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"golang.org/x/mod/modfile"
)

const goModuleFile = "go.mod"

type goModuleImport struct{ root, location string }

type goModuleIndex struct {
	roots      map[string]string
	incomplete bool
}

// Missing metadata blocks proof of external origin, but known modules still resolve locally.
func (modules goModuleIndex) externalEvidence() map[string]string {
	if modules.incomplete {
		return nil
	}
	return modules.roots
}

func (s Selection) pinnedGoModules(revision review.Revision) goModuleIndex {
	modules := goModuleIndex{roots: map[string]string{}}
	for _, pair := range s.snapshot.Files {
		source, link := pair.Base, pair.BaseIsSymlink
		if revision == review.Head {
			source, link = pair.Head, pair.HeadIsSymlink
		}
		if source == nil || path.Base(source.Path) != goModuleFile {
			continue
		}
		module := modfile.ModulePath([]byte(source.Content))
		if link || module == "" {
			modules.incomplete = true
			module = ""
		}
		modules.roots[path.Dir(source.Path)] = module
	}
	if s.context != nil {
		modules.checkMarkers(revision, s.context)
	}
	return modules
}

func (modules *goModuleIndex) checkMarkers(revision review.Revision, extra *review.StaticContext) {
	for _, gap := range extra.Missing {
		if gap.Revision == revision && gap.Path == "" {
			modules.incomplete = true
		}
	}
	for _, marker := range extra.ProjectMarkers {
		if marker.Revision != revision || path.Base(marker.Path) != goModuleFile {
			continue
		}
		dir := path.Dir(marker.Path)
		if !strings.Contains("/"+marker.Path, "/vendor/") && modules.roots[dir] == "" {
			modules.incomplete = true
			modules.roots[dir] = ""
		}
	}
}

func (modules goModuleIndex) moduleRoot(dir string) string {
	for root := dir; ; root = path.Dir(root) {
		if _, exists := modules.roots[root]; exists {
			return root
		}
		if root == path.Dir(root) {
			return ""
		}
	}
}

func (modules goModuleIndex) importPath(dir string) string {
	root := modules.moduleRoot(dir)
	module := modules.roots[root]
	if module == "" || root == dir {
		return module
	}
	return path.Join(module, strings.TrimPrefix(dir, root+"/"))
}

func (variant goPackageVariant) typeScope() string {
	return variant.directory + "#" + variant.name
}

func (modules goModuleIndex) importScopes(files map[string]analyzedSource) map[goModuleImport]string {
	imports := map[goModuleImport]string{}
	for _, source := range files {
		if !goPackageSource(source.path) || source.metrics.goConstrained {
			continue
		}
		variant := goSourceVariant(source)
		if variant.name == "" || variant.test {
			continue
		}
		dir := variant.directory
		key := goModuleImport{modules.moduleRoot(dir), modules.importPath(dir)}
		if key.location == "" {
			continue
		}
		scope := variant.typeScope()
		if prior, exists := imports[key]; exists && prior != scope {
			scope = ""
		}
		imports[key] = scope
	}
	return imports
}
