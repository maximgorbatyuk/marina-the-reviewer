package staticanalysis

import (
	"context"
	"errors"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const maxGoPackageEvidenceBytes = 4 * maxGoEvidenceBytes

type goPinnedFile struct {
	source *review.SourceSnapshot
	file   *ast.File
	group  goPackageVariant
}

type goPackageVariant struct {
	directory, name string
	test            bool
}

func goSourceVariant(source analyzedSource) goPackageVariant {
	directory := path.Dir(source.path)
	if !goPackageSource(source.path) {
		directory = source.path
	}
	return goPackageVariant{directory, source.metrics.packageName, goTestSource(source.path)}
}

func (variant goPackageVariant) visibleIn() []goPackageVariant {
	if variant.test {
		return []goPackageVariant{variant}
	}
	test := variant
	test.test = true
	return []goPackageVariant{variant, test}
}

type goPinnedPackage struct {
	goValueFacts
	bindings  *types.Package
	ambiguous map[string]bool
}

type goPinnedRevision struct {
	fset                *token.FileSet
	modules             goModuleIndex
	files               map[string]goPinnedFile
	groups              map[goPackageVariant][]*ast.File
	conditional         map[goPackageVariant]map[string]bool
	conditionalBindings map[*types.Package]map[string]bool
	blocked             map[string]bool
	imports             map[goModuleImport]goPackageVariant
	checked             map[goPackageVariant]goPinnedPackage
}

func goPinnedParser(s Selection, policy Policy, parse sourceMetricsParser) sourceMetricsParser {
	var revisions [2]*goPinnedRevision
	return func(ctx context.Context, source *review.SourceSnapshot, suffix string) (sourceMetrics, error) {
		if source == nil || source.Revision > review.Head {
			return parse(ctx, source, suffix)
		}
		revision := source.Revision
		if revisions[revision] == nil {
			revisions[revision] = indexPinnedGoRevision(ctx, s, policy, revision)
		}
		index := revisions[revision]
		file, ok := index.files[source.Path]
		if ok && source == file.source {
			pkg := index.check(ctx, file.group, 0)
			if pkg.info != nil {
				names := goPackageNames(ctx, file.file)
				proof := goProofFromFacts(ctx, pkg.goValueFacts, file.file)
				proof.packageChecked = true
				proof.ambiguousNames = pkg.ambiguous
				proof.conditionalNames = index.conditional[file.group]
				proof.pinnedRevision = index
				proof.moduleRoot = index.modules.moduleRoot(file.group.directory)
				unit := goMetricFile{
					source: source, file: file.file, physical: index.fset.File(file.file.Pos()), proof: proof,
				}
				return unit.measureParsed(ctx, names)
			}
		}
		return parse(ctx, source, suffix)
	}
}

func indexPinnedGoRevision(
	ctx context.Context, s Selection, policy Policy, revision review.Revision,
) *goPinnedRevision {
	index := &goPinnedRevision{
		fset: token.NewFileSet(), modules: s.goModules[revision], files: map[string]goPinnedFile{},
		groups: map[goPackageVariant][]*ast.File{}, blocked: map[string]bool{},
		imports: map[goModuleImport]goPackageVariant{}, checked: map[goPackageVariant]goPinnedPackage{},
		conditional: map[goPackageVariant]map[string]bool{}, conditionalBindings: map[*types.Package]map[string]bool{},
	}
	sources := goEvidenceSources(s, policy, revision, index.blocked)
	for _, name := range slices.Sorted(maps.Keys(sources)) {
		if ctx.Err() != nil {
			break
		}
		source := sources[name]
		excluded := !policy.IncludeGenerated && generatedSource(source.Content)
		index.add(ctx, source, excluded)
	}
	index.indexImports()
	return index
}

func goEvidenceSources(s Selection, policy Policy, revision review.Revision,
	blocked map[string]bool) map[string]*review.SourceSnapshot {
	sources := map[string]*review.SourceSnapshot{}
	for _, file := range s.snapshot.Files {
		name, source, available := goEvidenceSide(file, revision)
		if !available || !goPackageSource(name) || policy.pathExclusion(name) != "" {
			continue
		}
		if source == nil || fileLinkOrBinary(file, revision) || isLFSPointer(source) {
			blocked[path.Dir(name)] = true
			continue
		}
		sources[name] = source
	}
	markUnavailableGoSources(s.context, revision, blocked)
	return sources
}

func goEvidenceSide(file review.FileSnapshot, revision review.Revision) (string, *review.SourceSnapshot, bool) {
	if revision == review.Head {
		return file.NewPath, file.Head, file.Operation != "D"
	}
	return file.OldPath, file.Base, file.Operation != "A"
}

func markUnavailableGoSources(extra *review.StaticContext, revision review.Revision, blocked map[string]bool) {
	if extra == nil {
		return
	}
	for _, gap := range extra.Missing {
		if gap.Revision == revision && goPackageSource(gap.Path) {
			blocked[path.Dir(gap.Path)] = true
		}
	}
}

func (index *goPinnedRevision) add(ctx context.Context, source *review.SourceSnapshot, excluded bool) {
	dir := path.Dir(source.Path)
	if len(source.Content) > maxGoEvidenceBytes {
		index.blocked[dir] = true
		return
	}
	file, err := parseGoFile(index.fset, source)
	if err != nil || !goEvidenceWithinBudget(ctx, file) {
		index.blocked[dir] = true
		return
	}
	physical := index.fset.File(file.Pos())
	variant := goPackageVariant{dir, file.Name.Name, goTestSource(source.Path)}
	if excluded || goConstrainedSource(source.Path, source.Content[:physical.Offset(file.Package)]) {
		index.addConditionalNames(ctx, variant, file)
		return
	}
	index.files[source.Path] = goPinnedFile{source, file, variant}
	index.groups[variant] = append(index.groups[variant], file)
}

func (index *goPinnedRevision) addConditionalNames(ctx context.Context, variant goPackageVariant, file *ast.File) {
	names := goPackageNames(ctx, file)
	for _, target := range variant.visibleIn() {
		if index.conditional[target] == nil {
			index.conditional[target] = map[string]bool{}
		}
		maps.Copy(index.conditional[target], names)
	}
}

func goPackageSource(filename string) bool {
	base := path.Base(filename)
	return strings.HasSuffix(base, ".go") && !strings.HasPrefix(base, "_") && !strings.HasPrefix(base, ".")
}

func goTestSource(filename string) bool {
	return strings.HasSuffix(filename, "_test.go")
}

func (proof goErrorProof) conditionalPackageNames(pkg *types.Package) map[string]bool {
	if pkg == nil {
		return proof.conditionalNames
	}
	if proof.pinnedRevision == nil {
		return nil
	}
	return proof.pinnedRevision.conditionalBindings[pkg]
}

func (index *goPinnedRevision) shadowedPredeclaredType(actual types.Type, names map[string]bool) bool {
	if index == nil || len(index.conditionalBindings) == 0 {
		return false
	}
	for {
		alias, ok := actual.(*types.Alias)
		if !ok {
			return names[goPredeclaredTypeName(actual)]
		}
		if alias.Obj().Pkg() == nil {
			return names[alias.Obj().Name()]
		}
		names = index.conditionalBindings[alias.Obj().Pkg()]
		actual = alias.Rhs()
	}
}

func goPredeclaredTypeName(actual types.Type) string {
	switch typ := actual.(type) {
	case *types.Basic:
		if object, ok := types.Universe.Lookup(typ.Name()).(*types.TypeName); ok {
			return object.Name()
		}
	case *types.Named:
		if typ.Obj().Pkg() == nil {
			return typ.Obj().Name()
		}
	}
	return ""
}

func (index *goPinnedRevision) indexImports() {
	for variant := range index.groups {
		if variant.test {
			continue
		}
		location := index.modules.importPath(variant.directory)
		if location == "" {
			continue
		}
		key := goModuleImport{index.modules.moduleRoot(variant.directory), location}
		if prior, exists := index.imports[key]; exists && prior != variant {
			index.imports[key] = goPackageVariant{}
			continue
		}
		index.imports[key] = variant
	}
}

func (index *goPinnedRevision) packageFiles(variant goPackageVariant) []*ast.File {
	files := index.groups[variant]
	if variant.test {
		regular := variant
		regular.test = false
		files = slices.Concat(index.groups[regular], files)
	}
	total := 0
	for _, file := range files {
		total += index.fset.File(file.Pos()).Size()
		if total > maxGoPackageEvidenceBytes {
			return nil
		}
	}
	return files
}

func (index *goPinnedRevision) check(ctx context.Context, variant goPackageVariant, depth int) goPinnedPackage {
	if pkg, exists := index.checked[variant]; exists {
		return pkg
	}
	if ctx.Err() != nil || depth >= maxGoBindingDepth || index.blocked[variant.directory] {
		return goPinnedPackage{}
	}
	files := index.packageFiles(variant)
	if len(files) == 0 {
		return goPinnedPackage{}
	}
	// A provisional unavailable entry prevents recursive imports from reentering the checker.
	index.checked[variant] = goPinnedPackage{}
	importer := goPinnedImporter{
		ctx: ctx, index: index, root: index.modules.moduleRoot(variant.directory), depth: depth + 1,
	}
	location := index.modules.importPath(variant.directory)
	if location == "" {
		location = "review/" + variant.name
	}
	facts, pkg := checkGoTypeFacts(location, index.fset, files, importer)
	values := newGoValueFacts(facts)
	for _, file := range files {
		values.addFile(ctx, file, goPackageNames(ctx, file))
	}
	evidence := goPinnedPackage{values, pkg, ambiguousGoPackageNames(ctx, files)}
	index.checked[variant] = evidence
	if pkg != nil && len(index.conditional[variant]) != 0 {
		index.conditionalBindings[pkg] = index.conditional[variant]
	}
	return evidence
}

type goPinnedImporter struct {
	ctx   context.Context
	index *goPinnedRevision
	root  string
	depth int
}

var errGoPinnedImport = errors.New("pinned Go package unavailable")

func (importer goPinnedImporter) Import(location string) (*types.Package, error) {
	index := importer.index
	variant, ok := index.imports[goModuleImport{importer.root, location}]
	if !ok || variant.directory == "" {
		return nil, errGoPinnedImport
	}
	pkg := index.check(importer.ctx, variant, importer.depth)
	if pkg.bindings == nil || !pkg.bindings.Complete() || len(pkg.ambiguous) > 0 {
		return nil, errGoPinnedImport
	}
	return pkg.bindings, nil
}
