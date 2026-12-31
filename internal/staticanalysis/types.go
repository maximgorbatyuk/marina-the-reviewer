package staticanalysis

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type typePart struct {
	name                     string
	start, end               int
	fields                   int
	methods                  []string
	dependencies, references []string
	goAllocationTypes        []goAllocationType
	partial, extension       bool
	reasons                  map[RuleID]string
	position                 Range
	javaSAM                  *javaFunctionalSignature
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
	webProject    webProject
	webGlobals    map[typeIdentity]typeIdentity
	files         map[string]analyzedSource
	types         map[typeIdentity]*indexedType
	javaNames     map[typeIdentity]typeIdentity
	rustModules   map[string]rustTypeModule
	rustLimits    map[string]bool
	rustAliases   map[typeIdentity]typeAliasBinding
	goAliases     map[typeIdentity]typeAliasBinding
	goShadowed    map[typeIdentity]bool
	goImports     map[goModuleImport]string
	goModuleRoots goModuleIndex
	goModules     map[string]string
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

type webSourceKey struct {
	path, digest string
	jsx          jsxRuntime
}

func (s Selection) parseMetrics(ctx context.Context, source *review.SourceSnapshot, suffix string) (sourceMetrics, error) {
	language := DetectLanguage(source.Path)
	parse := structuralAdapters[language].parse
	if language != JavaScript && language != TypeScript {
		return parse(ctx, source, suffix)
	}
	runtime := s.webProjects[source.Revision].jsx(source.Path, suffix)
	key := webSourceKey{source.Path, source.Sha256, runtime}
	if metrics, exists := s.webCache[key]; exists {
		return metrics, ctx.Err()
	}
	metrics, err := parseWebSource(ctx, source, suffix, language, runtime)
	if err == nil {
		s.webCache[key] = metrics
	}
	return metrics, err
}

func (s *Selection) contextSuffixes(policy Policy) []string {
	languages := map[Language]bool{}
	webConfig := false
	for _, file := range s.files {
		if file.coverage.Status != coverageChecked {
			continue
		}
		language := file.coverage.Language
		if language == TypeScript && typeSourcesEnabled(policy, language) ||
			(language == JavaScript || language == TypeScript) && policy.Rule(language, UnusedImport).Enabled {
			webConfig = true
		}
		if typeSourcesEnabled(policy, language) {
			languages[language], s.typeContext = true, true
		} else if duplicatesEnabled(policy, language) || language == Go && policy.Rule(Go, IgnoredError).Enabled {
			languages[language] = true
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
	if webConfig {
		suffixes = append(suffixes, webConfigNames...)
	}
	return suffixes
}

func (s *Selection) prepareTypeContext(ctx context.Context, policy Policy) error {
	suffixes := s.contextSuffixes(policy)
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
		index.goShadowed = map[typeIdentity]bool{}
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
			for _, builtin := range []string{"new", "make"} {
				if source.metrics.goNames[builtin] {
					index.goShadowed[typeIdentity{scope, builtin}] = true
				}
			}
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

func (index typeSourceIndex) scope(source analyzedSource) string {
	switch index.language {
	case Go:
		return goSourceVariant(source).typeScope()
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

const (
	boolKeyword    = "bool"
	booleanKeyword = "boolean"
	tsUnknownType  = "unknown"
	stringKeyword  = "string"
	voidKeyword    = "void"
	byteKeyword    = "byte"
	charKeyword    = "char"
)

func typeScalar(language Language, name string) bool {
	switch language {
	case Go:
		return slices.Contains([]string{
			"any", boolKeyword, byteKeyword, "comparable", "complex64", "complex128", "error", "float32", "float64",
			"int", "int8", "int16", "int32", "int64", "rune", stringKeyword, "uint", "uint8", "uint16", "uint32",
			"uint64", "uintptr",
		}, name)
	case Java:
		return slices.Contains([]string{
			booleanKeyword, byteKeyword, charKeyword, "double", "float", "int", "long", "short", voidKeyword,
		}, name)
	case CSharp:
		return slices.Contains([]string{
			boolKeyword, byteKeyword, charKeyword, "decimal", "double", "dynamic", "float", "int", "long",
			"nint", "nuint", "object", "sbyte", "short", stringKeyword, "uint", "ulong", "ushort", voidKeyword,
			"System.Boolean",
		}, name)
	case Rust:
		return slices.Contains([]string{
			boolKeyword, charKeyword, "f32", "f64", "i8", "i16", "i32", "i64", "i128", "isize", "str", "u8", "u16", "u32",
			"u64", "u128", "usize", "()", "!",
		}, name)
	case JavaScript, TypeScript:
		return slices.Contains([]string{
			"any", "bigint", booleanKeyword, "never", "null", "number", "object",
			stringKeyword, "symbol", "undefined", tsUnknownType, voidKeyword,
		}, name)
	}
	return false
}
