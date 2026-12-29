package staticanalysis

import (
	"cmp"
	"context"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"golang.org/x/mod/modfile"
)

type typePart struct {
	name                     string
	start, end               int
	fields                   int
	methods                  []string
	dependencies, references []string
	partial, extension       bool
	reasons                  map[RuleID]string
	position                 Range
}

type typeIdentity struct{ scope, name string }

type typeLocation struct {
	*typePart
	file   string
	report bool
}

type indexedType struct {
	parts        []typeLocation
	declarations int
	allPartial   bool
}

type typeAliasBinding struct{ path, target string }

type typeSourceIndex struct {
	language      Language
	files         map[string]analyzedSource
	types         map[typeIdentity]*indexedType
	javaNames     map[typeIdentity]typeIdentity
	rustModules   map[string]rustTypeModule
	rustLimits    map[string]bool
	rustAliases   map[typeIdentity]typeAliasBinding
	goAliases     map[typeIdentity]typeAliasBinding
	goImports     map[string]string
	globalAliases map[typeIdentity]typeAliasBinding
	markers       []string
	gaps          []string
}

func typesEnabled(policy Policy, language Language) bool {
	return slices.ContainsFunc(typeRuleIDs(), func(id RuleID) bool { return policy.Rule(language, id).Enabled })
}

func typeSourcesEnabled(policy Policy, language Language) bool {
	return typesEnabled(policy, language) || policy.Rule(language, MaxBooleanParameters).Enabled
}

type webSourceKey struct{ path, digest string }

func (s Selection) parseMetrics(ctx context.Context, source *review.SourceSnapshot, suffix string) (sourceMetrics, error) {
	language := DetectLanguage(source.Path)
	parse := structuralAdapters[language].parse
	if language != JavaScript && language != TypeScript {
		return parse(ctx, source, suffix)
	}
	key := webSourceKey{source.Path, source.Sha256}
	if metrics, exists := s.webCache[key]; exists {
		return metrics, ctx.Err()
	}
	metrics, err := parse(ctx, source, suffix)
	if err == nil {
		s.webCache[key] = metrics
	}
	return metrics, err
}

func (s *Selection) prepareTypeContext(ctx context.Context, policy Policy) error {
	languages := map[Language]bool{}
	for _, file := range s.files {
		if file.coverage.Status == "checked" {
			language := file.coverage.Language
			if typeSourcesEnabled(policy, language) {
				languages[language], s.typeContext = true, true
			} else if duplicatesEnabled(policy, language) {
				languages[language] = true
			}
		}
	}
	if languages[TypeScript] && typeSourcesEnabled(policy, TypeScript) {
		languages[JavaScript] = true
	}
	var suffixes []string
	for _, suffix := range languageSuffixes {
		if languages[suffix.language] {
			suffixes = append(suffixes, suffix.suffix)
		}
	}
	if len(suffixes) == 0 {
		return ctx.Err()
	}
	extra, err := review.PrepareStaticContext(ctx, s.snapshot, suffixes, func(path string) bool {
		return policy.pathExclusion(path) != ""
	})
	if err != nil {
		return err
	}
	if err := extra.Validate(ctx, s.snapshot); err != nil {
		return err
	}
	s.context = &extra
	return nil
}

func (s Selection) analyzeTypes(ctx context.Context, policy Policy, language Language, parse func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error), before, after []analyzedSource, results map[string]structuralFileResult) error {
	var markers, gaps [2][]string
	beforeFunctions, afterFunctions := before, after
	measureDuplicates := duplicatesEnabled(policy, language)
	changedBase := map[string]bool{}
	includeJavaScript := language == TypeScript && typeSourcesEnabled(policy, TypeScript)
	if includeJavaScript {
		before, after = slices.Clone(before), slices.Clone(after)
		for _, file := range s.snapshot.Files {
			for revision, source := range []*review.SourceSnapshot{file.Base, file.Head} {
				if source == nil || revision == int(review.Base) && file.BaseIsSymlink ||
					revision == int(review.Head) && (file.HeadIsSymlink || file.IsBinary || file.IsLFS || file.IsSubmodule) {
					continue
				}
				actual, suffix := matchLanguage(source.Path)
				if actual != JavaScript || policy.sourceExclusion(source.Path, source) != "" ||
					strings.HasPrefix(source.Content, "version https://git-lfs.github.com/spec/v1\n") {
					continue
				}
				metrics, err := parse(ctx, source, suffix)
				if err != nil {
					return err
				}
				entry := analyzedSource{path: source.Path, language: JavaScript, metrics: metrics}
				if revision == int(review.Base) {
					before = append(before, entry)
				} else {
					after = append(after, entry)
				}
			}
		}
	}
	for _, file := range s.snapshot.Files {
		excludedBase := policy.sourceExclusion(file.OldPath, file.Base) != ""
		excludedHead := policy.sourceExclusion(file.NewPath, file.Head) != ""
		if measureDuplicates && file.Operation != "A" && file.Operation != "C" && file.Operation != "context" &&
			DetectLanguage(file.OldPath) == language && !excludedBase {
			changedBase[file.OldPath] = true
		}
		if file.Operation != "A" && DetectLanguage(file.OldPath) == language && !excludedBase &&
			(file.Base == nil || file.BaseIsSymlink || strings.HasPrefix(file.Base.Content, "version https://git-lfs.github.com/spec/v1\n")) {
			gaps[review.Base] = append(gaps[review.Base], file.OldPath)
		}
		if file.Operation != "D" && DetectLanguage(file.NewPath) == language && !excludedHead &&
			(file.Head == nil || file.HeadIsSymlink || file.IsBinary || file.IsLFS || file.IsSubmodule) {
			gaps[review.Head] = append(gaps[review.Head], file.NewPath)
		}
	}
	if s.context != nil {
		before, after = slices.Clone(before), slices.Clone(after)
		type sourceKey struct{ path, digest string }
		cached := map[sourceKey]sourceMetrics{}
		for i := range s.context.Sources {
			if err := ctx.Err(); err != nil {
				return err
			}
			source := &s.context.Sources[i]
			actual, suffix := matchLanguage(source.Path)
			if actual != language && (!includeJavaScript || actual != JavaScript) {
				continue
			}
			if policy.sourceExclusion(source.Path, source) != "" {
				continue
			}
			key := sourceKey{source.Path, source.Sha256}
			metrics, alreadyParsed := cached[key]
			if !alreadyParsed {
				var err error
				metrics, err = parse(ctx, source, suffix)
				if err != nil {
					return err
				}
				cached[key] = metrics
			}
			entry := analyzedSource{path: source.Path, language: actual, metrics: metrics}
			if source.Revision == review.Base {
				before = append(before, entry)
			} else {
				after = append(after, entry)
			}
		}
		for _, marker := range s.context.ProjectMarkers {
			markers[marker.Revision] = append(markers[marker.Revision], marker.Path)
		}
		for _, gap := range s.context.Missing {
			if gap.Path == "" || DetectLanguage(gap.Path) == language {
				gaps[gap.Revision] = append(gaps[gap.Revision], gap.Path)
			}
		}
	}
	if measureDuplicates {
		compareDuplicates(ctx, language, policy, before, after, gaps, changedBase, results)
	}
	if !typeSourcesEnabled(policy, language) {
		return ctx.Err()
	}
	base := indexTypes(ctx, language, before, markers[review.Base], gaps[review.Base])
	head := indexTypes(ctx, language, after, markers[review.Head], gaps[review.Head])
	if language == Go {
		base.indexGoImports(s.snapshot, review.Base)
		head.indexGoImports(s.snapshot, review.Head)
	}
	if policy.Rule(language, MaxBooleanParameters).Enabled && (language == CSharp || language == TypeScript || language == Rust) {
		base.resolveBooleanReferences(ctx, beforeFunctions)
		head.resolveBooleanReferences(ctx, afterFunctions)
	}
	if typesEnabled(policy, language) {
		head.compare(ctx, base, policy, results)
	}
	return ctx.Err()
}

func indexTypes(ctx context.Context, language Language, sources []analyzedSource, markers, gaps []string) typeSourceIndex {
	index := typeSourceIndex{language: language, files: make(map[string]analyzedSource, len(sources)), types: map[typeIdentity]*indexedType{}, markers: markers, gaps: gaps}
	for _, source := range sources {
		index.files[source.path] = source
	}
	if language == Rust {
		index.rustModules, index.rustLimits = rustTypeModules(ctx, index.files)
		index.rustAliases = map[typeIdentity]typeAliasBinding{}
	}
	if language == Java {
		index.javaNames = map[typeIdentity]typeIdentity{}
	}
	if language == Go {
		index.goAliases = map[typeIdentity]typeAliasBinding{}
	}
	if language == CSharp {
		index.globalAliases = map[typeIdentity]typeAliasBinding{}
	}
	for _, source := range sources {
		if ctx.Err() != nil {
			break
		}
		scope := index.scope(source)
		if !source.metrics.complete {
			index.gaps = append(index.gaps, source.path)
			continue
		}
		if language == Go {
			for name, target := range source.metrics.typeAliases {
				if strings.HasSuffix(target, "#") {
					continue
				}
				key := typeIdentity{scope, name}
				if prior, exists := index.goAliases[key]; exists && prior.target != target {
					index.goAliases[key] = typeAliasBinding{}
				} else {
					index.goAliases[key] = typeAliasBinding{source.path, target}
				}
			}
		}
		if language == CSharp {
			for key, target := range source.metrics.typeAliases {
				if name, global := strings.CutPrefix(key, "global:"); global {
					alias := typeIdentity{scope, name}
					if prior, exists := index.globalAliases[alias]; exists && prior.target != target {
						index.globalAliases[alias] = typeAliasBinding{}
					} else {
						index.globalAliases[alias] = typeAliasBinding{source.path, target}
					}
				}
			}
		}
		if language == Rust {
			for name, target := range source.metrics.typeAliases {
				if strings.HasPrefix(name, "module:") {
					continue
				}
				canonical := rustScopedType(index.rustModules[source.path].prefix, name)
				alias := typeIdentity{scope, canonical}
				if prior, exists := index.rustAliases[alias]; exists && prior.target != target {
					index.rustAliases[alias] = typeAliasBinding{}
				} else {
					index.rustAliases[alias] = typeAliasBinding{source.path, target}
				}
			}
		}
		for i := range source.metrics.types {
			part := &source.metrics.types[i]
			name := part.name
			if language == Rust {
				name = rustScopedType(index.rustModules[source.path].prefix, name)
			}
			key := typeIdentity{scope, name}
			group := index.types[key]
			if group == nil {
				group = &indexedType{allPartial: true}
				index.types[key] = group
			}
			if !part.extension {
				group.declarations++
				group.allPartial = group.allPartial && part.partial
			}
			group.parts = append(group.parts, typeLocation{typePart: part, file: source.path, report: source.report})
			if language == Java {
				stem := typeIdentity{scope, javaTypeStem(name)}
				if prior, exists := index.javaNames[stem]; !exists || prior == key {
					index.javaNames[stem] = key
				} else {
					index.javaNames[stem] = typeIdentity{}
				}
			}
		}
	}
	return index
}

func (index *typeSourceIndex) indexGoImports(snapshot review.Snapshot, revision review.Revision) {
	modules := map[string]string{}
	for _, pair := range snapshot.Files {
		source := pair.Base
		if revision == review.Head {
			source = pair.Head
		}
		if source != nil && path.Base(source.Path) == "go.mod" {
			if module := modfile.ModulePath([]byte(source.Content)); module != "" {
				modules[path.Dir(source.Path)] = module
			}
		}
	}
	index.goImports = map[string]string{}
	for _, source := range index.files {
		if pkg := source.metrics.packageName; pkg != "" && !strings.HasSuffix(pkg, "_test") {
			dir := path.Dir(source.path)
			for root := dir; ; root = path.Dir(root) {
				if module := modules[root]; module != "" {
					relative := ""
					if root != dir {
						relative = strings.TrimPrefix(dir, root+"/")
					}
					key, scope := path.Join(module, relative), index.scope(source)
					if prior, exists := index.goImports[key]; exists && prior != scope {
						index.goImports[key] = ""
					} else {
						index.goImports[key] = scope
					}
					break
				}
				if root == "." {
					break
				}
			}
		}
	}
}

func (index typeSourceIndex) scope(source analyzedSource) string {
	switch index.language {
	case Go:
		return path.Dir(source.path) + "#" + source.metrics.packageName
	case Java:
		if project := index.project(source.path, "pom.xml", "build.gradle", "build.gradle.kts"); project != "" {
			return project
		}
		dir := path.Dir(source.path)
		pkg := strings.ReplaceAll(source.metrics.packageName, ".", "/")
		if pkg != "" && dir == pkg {
			return "."
		}
		return strings.TrimSuffix(dir, "/"+pkg)
	case CSharp:
		if strings.HasSuffix(strings.ToLower(source.path), ".csx") {
			return source.path
		}
		return index.project(source.path, ".csproj")
	case Rust:
		if root := index.rustModules[source.path].root; root != "" {
			return root
		}
		return source.path
	case JavaScript, TypeScript:
		return source.path
	}
	return source.path
}

func javaTypeStem(name string) string {
	if !strings.Contains(name, "`") {
		return name
	}
	parts := strings.Split(name, ".")
	for i, part := range parts {
		parts[i], _, _ = strings.Cut(part, "`")
	}
	return strings.Join(parts, ".")
}

func (index typeSourceIndex) project(filename string, suffixes ...string) string {
	dir := path.Dir(filename)
	best := ""
	ambiguous := false
	for _, marker := range index.markers {
		parent := path.Dir(marker)
		if parent != "." && dir != parent && !strings.HasPrefix(dir, parent+"/") {
			continue
		}
		for _, suffix := range suffixes {
			matches := path.Base(marker) == suffix || strings.HasPrefix(suffix, ".") && strings.HasSuffix(strings.ToLower(marker), suffix)
			if matches {
				if best == "" || len(parent) > len(path.Dir(best)) {
					best, ambiguous = marker, false
				} else if index.language == CSharp && parent == path.Dir(best) && marker != best {
					ambiguous = true
				}
			}
		}
	}
	if ambiguous {
		return "\x00" + path.Dir(best)
	}
	if best != "" {
		return path.Dir(best)
	}
	return ""
}

func (index typeSourceIndex) couldHaveMoreParts(identity typeIdentity, location typeLocation) bool {
	for _, missing := range index.gaps {
		if missing == "" {
			return true
		}
		switch index.language {
		case Go:
			if path.Dir(missing) == path.Dir(location.file) {
				return true
			}
		case CSharp:
			if index.project(missing, ".csproj") == identity.scope {
				return true
			}
		case Rust:
			if missing == location.file || index.rustModules[missing].root == identity.scope {
				return true
			}
		default:
			if missing == location.file {
				return true
			}
		}
	}
	return false
}

func (index typeSourceIndex) resolve(source analyzedSource, owner, name string, depth int) (typeIdentity, bool) {
	if depth >= 24 || name == "" {
		return typeIdentity{}, false
	}
	if module, exported, ok := strings.Cut(name, "#"); ok {
		if index.language == Go {
			if scope := index.goImports[module]; scope != "" {
				return index.find(scope, exported)
			}
			return typeIdentity{}, false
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
	scope := index.scope(source)
	if index.language == Rust {
		if primitive, ok := strings.CutPrefix(name, rustPrimitivePrefix); ok {
			return typeIdentity{}, typeScalar(Rust, primitive)
		}
		module := index.rustModules[source.path].prefix
		if !strings.Contains(name, "::") && owner != "" {
			if id, found := index.find(scope, rustJoined(rustEnclosing(owner), name)); found {
				return id, true
			}
		}
		if id, found := index.find(scope, rustScopedType(module, name)); found {
			return id, true
		}
		if alias := source.metrics.typeAliases[name]; alias != "" && alias != name {
			return index.resolve(source, owner, alias, depth+1)
		}
		canonical := rustScopedType(module, name)
		if alias, found := index.rustAliases[typeIdentity{scope, canonical}]; found && alias.target != canonical {
			return index.resolve(index.files[alias.path], canonical, alias.target, depth+1)
		}
		return typeIdentity{}, typeScalar(Rust, name)
	}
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
	if id, found := index.find(scope, name); found {
		return id, true
	}
	if alias := source.metrics.typeAliases[name]; alias != "" && alias != name {
		return index.resolve(source, owner, alias, depth+1)
	}
	if alias, exists := index.goAliases[typeIdentity{scope, name}]; exists {
		if alias.target == "" || alias.target == name {
			return typeIdentity{}, false
		}
		return index.resolve(index.files[alias.path], "", alias.target, depth+1)
	}
	if alias, found := index.globalAlias(scope, name); found {
		if alias.target == "" || alias.target == name {
			return typeIdentity{}, false
		}
		return index.resolve(index.files[alias.path], "", alias.target, depth+1)
	}
	if prefix, suffix, qualified := strings.Cut(name, "."); qualified {
		if alias := source.metrics.typeAliases[prefix]; alias != "" && alias != prefix {
			separator := "."
			if strings.HasSuffix(alias, "#") {
				separator = ""
			}
			return index.resolve(source, owner, alias+separator+suffix, depth+1)
		}
	}
	if index.language == Java && !strings.Contains(name, ".") && source.metrics.packageName != "" {
		if id, found := index.find(scope, source.metrics.packageName+"."+name); found {
			return id, true
		}
	}
	if (index.language == Java || index.language == CSharp) && !strings.Contains(name, ".") {
		var candidate typeIdentity
		for key, namespace := range source.metrics.typeAliases {
			if strings.HasPrefix(key, "namespace:") {
				if id, found := index.find(scope, namespace+"."+name); found {
					if candidate.name != "" && candidate != id {
						return typeIdentity{}, false
					}
					candidate = id
				}
			}
		}
		if candidate.name != "" {
			return candidate, true
		}
	}
	if typeScalar(index.language, name) {
		return typeIdentity{}, true
	}
	return typeIdentity{}, false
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
	if index.language == CSharp && name == "System.Boolean" || index.language == CSharp && name == "bool" || index.language == TypeScript && name == "boolean" {
		return true, true
	}
	if index.language == Rust {
		if primitive, ok := strings.CutPrefix(name, rustPrimitivePrefix); ok {
			return primitive == "bool", typeScalar(Rust, primitive)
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
		return name == "bool", typeScalar(Rust, name)
	}
	if index.language == TypeScript && (name == "any" || name == "unknown") {
		return false, false
	}
	if module, exported, ok := strings.Cut(name, "#"); index.language == TypeScript && ok && strings.HasPrefix(module, ".") {
		if target, found := index.importedFile(path.Join(path.Dir(source.path), module)); found {
			return index.booleanType(target, "", target.metrics.typeAliases["export:"+exported], depth+1)
		}
		return false, false
	}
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

func (index typeSourceIndex) measurements(ctx context.Context, identity typeIdentity, group *indexedType) (map[RuleID]int, map[RuleID]string) {
	values, reasons := map[RuleID]int{}, map[RuleID]string{}
	methods := map[string]bool{}
	dependencies, references := map[typeIdentity]bool{}, map[typeIdentity]bool{}
	if strings.HasPrefix(identity.scope, "\x00") || group.declarations == 0 || group.declarations > 1 && !group.allPartial {
		reason := "type_declaration_unavailable"
		if strings.HasPrefix(identity.scope, "\x00") {
			reason = "type_project_ambiguous"
		}
		for _, id := range typeRuleIDs() {
			reasons[id] = reason
		}
		return values, reasons
	}
	for _, location := range group.parts {
		if ctx.Err() != nil {
			break
		}
		for id, reason := range location.reasons {
			reasons[id] = reason
		}
		values[MaxFieldsPerType] += location.fields
		for _, name := range location.methods {
			methods[name] = true
		}
		for _, collection := range []struct {
			rule  RuleID
			names []string
			seen  map[typeIdentity]bool
		}{
			{MaxDependenciesPerType, location.dependencies, dependencies},
			{MaxReferencedTypes, location.references, references},
		} {
			for _, name := range collection.names {
				if ctx.Err() != nil {
					break
				}
				target, known := index.resolve(index.files[location.file], identity.name, name, 0)
				if !known {
					reasons[collection.rule] = "referenced_type_unresolved"
				} else if target.name != "" && target != identity {
					collection.seen[target] = true
				}
			}
		}
	}
	values[MaxMethodsPerType] = len(methods)
	values[MaxDependenciesPerType], values[MaxReferencedTypes] = len(dependencies), len(references)
	if (index.language == Go || index.language == Rust || group.allPartial) && index.couldHaveMoreParts(identity, group.parts[0]) {
		for _, id := range typeRuleIDs() {
			reasons[id] = "type_context_incomplete"
		}
	}
	if index.language == Rust && index.rustLimits[identity.scope] {
		for _, id := range []RuleID{MaxMethodsPerType, MaxDependenciesPerType, MaxReferencedTypes} {
			reasons[id] = "rust_module_resolution_limited"
		}
	}
	return values, reasons
}

func (index typeSourceIndex) compare(ctx context.Context, base typeSourceIndex, policy Policy, results map[string]structuralFileResult) {
	keys := make([]typeIdentity, 0, len(index.types))
	for identity := range index.types {
		keys = append(keys, identity)
	}
	slices.SortFunc(keys, func(a, b typeIdentity) int { return cmp.Or(cmp.Compare(a.scope, b.scope), cmp.Compare(a.name, b.name)) })
	for _, identity := range keys {
		if ctx.Err() != nil {
			return
		}
		group := index.types[identity]
		var anchor *typeLocation
		for i := range group.parts {
			location := &group.parts[i]
			if location.report && (anchor == nil || index.anchorPriority(*location) > index.anchorPriority(*anchor)) {
				anchor = location
			}
		}
		if anchor == nil {
			continue
		}
		current, limitations := index.measurements(ctx, identity, group)
		oldIdentity := identity
		if predecessor := index.files[anchor.file].predecessor; predecessor != "" && identity.scope == anchor.file {
			oldIdentity.scope = predecessor
		}
		previous := base.types[oldIdentity]
		var old map[RuleID]int
		var oldLimitations map[RuleID]string
		if previous != nil {
			old, oldLimitations = base.measurements(ctx, oldIdentity, previous)
		}
		result := results[anchor.file]
		for _, id := range typeRuleIDs() {
			setting := policy.Rule(index.language, id)
			if !setting.Enabled {
				continue
			}
			if reason := cmp.Or(limitations[id], oldLimitations[id]); reason != "" {
				limitTypeParts(results, group, id, reason)
				result = results[anchor.file]
				continue
			}
			if previous == nil && base.couldHaveMoreParts(oldIdentity, *anchor) {
				limitTypeParts(results, group, id, "type_base_context_incomplete")
				result = results[anchor.file]
				continue
			}
			var measurement *int
			if previous != nil {
				value := old[id]
				measurement = &value
			}
			finding, ok := structuralMetricFinding(id, setting, anchor.position, measurement, current[id])
			if !ok || anchor.position == (Range{}) {
				continue
			}
			finding.DeclaringType = identity.name
			for _, other := range group.parts {
				if other.typePart != anchor.typePart && other.position != (Range{}) && len(finding.Related) < 32 {
					finding.Related = append(finding.Related, RelatedLocation{Path: other.file, Range: other.position})
				}
			}
			slices.SortFunc(finding.Related, compareRelatedLocations)
			if len(result.findings) >= maxAnalyzerFindingsPerFile {
				for _, limited := range typeRuleIDs() {
					result.limitRule(limited, "type_finding_limit")
				}
				break
			}
			result.findings = append(result.findings, finding)
			results[anchor.file] = result
		}
		results[anchor.file] = result
	}
}

func (index typeSourceIndex) anchorPriority(location typeLocation) int {
	priority := 0
	if !location.extension {
		priority++
	}
	end := location.position.EndLine
	if location.position.EndColumn == 1 {
		end--
	}
	for _, hunk := range index.files[location.file].hunks {
		line := hunkTextOffset(hunk.NewStart, hunk.NewCount) + 1
		if line > end || line+hunk.NewCount <= location.position.StartLine {
			continue
		}
		for _, row := range hunk.Lines {
			if line > end {
				break
			}
			if row == "" || row[0] == '-' || row[0] == '\\' {
				continue
			}
			if row[0] == '+' && line >= location.position.StartLine {
				return priority + 2
			}
			line++
		}
	}
	return priority
}

func limitTypeParts(results map[string]structuralFileResult, group *indexedType, id RuleID, reason string) {
	for _, location := range group.parts {
		if location.report {
			result := results[location.file]
			result.limitRule(id, reason)
			results[location.file] = result
		}
	}
}

func finishTypeParts(ctx context.Context, source string, parts []typePart) error {
	points := make([]metricPositionPoint, 0, 2*len(parts))
	for i := range parts {
		if err := ctx.Err(); err != nil {
			return err
		}
		part := &parts[i]
		if part.start < 0 || part.end <= part.start || part.end > len(source) {
			if part.reasons == nil {
				part.reasons = map[RuleID]string{}
			}
			for _, id := range typeRuleIDs() {
				part.reasons[id] = "invalid_syntax_range"
			}
			continue
		}
		points = append(points, metricPositionPoint{part.start, &part.position.StartLine, &part.position.StartColumn},
			metricPositionPoint{part.end, &part.position.EndLine, &part.position.EndColumn})
	}
	return assignMetricPositions(ctx, source, points)
}

func typeScalar(language Language, name string) bool {
	switch language {
	case Go:
		return slices.Contains([]string{"any", "bool", "byte", "comparable", "complex64", "complex128", "error", "float32", "float64", "int", "int8", "int16", "int32", "int64", "rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr"}, name)
	case Java:
		return slices.Contains([]string{"boolean", "byte", "char", "double", "float", "int", "long", "short", "void"}, name)
	case CSharp:
		return slices.Contains([]string{"bool", "byte", "char", "decimal", "double", "dynamic", "float", "int", "long", "nint", "nuint", "object", "sbyte", "short", "string", "uint", "ulong", "ushort", "void", "System.Boolean"}, name)
	case Rust:
		return slices.Contains([]string{"bool", "char", "f32", "f64", "i8", "i16", "i32", "i64", "i128", "isize", "str", "u8", "u16", "u32", "u64", "u128", "usize", "()", "!"}, name)
	case JavaScript, TypeScript:
		return slices.Contains([]string{"any", "bigint", "boolean", "never", "null", "number", "object", "string", "symbol", "undefined", "unknown", "void"}, name)
	}
	return false
}
