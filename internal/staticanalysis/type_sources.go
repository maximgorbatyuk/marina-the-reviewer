package staticanalysis

import (
	"context"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type typeSources struct {
	files         [2][]analyzedSource
	markers, gaps [2][]string
	changedBase   map[string]bool
}

func (s Selection) analyzeTypes(ctx context.Context, a languageAnalysis) error {
	sources := typeSources{files: [2][]analyzedSource{a.before, a.after}, changedBase: map[string]bool{}}
	includeJS := a.language == TypeScript && typeSourcesEnabled(a.policy, TypeScript)
	if includeJS || s.context != nil {
		sources.files[review.Base] = slices.Clone(a.before)
		sources.files[review.Head] = slices.Clone(a.after)
	}
	for _, file := range s.snapshot.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		sources.recordAvailability(a, file)
		if !includeJS {
			continue
		}
		if err := sources.addJavaScript(ctx, a, file); err != nil {
			return err
		}
	}
	if s.context != nil {
		if err := sources.addContext(ctx, a, s.context, includeJS); err != nil {
			return err
		}
	}
	if duplicatesEnabled(a.policy, a.language) {
		byRevision := duplicateSources(ctx, s.snapshot.Files, a, sources)
		byRevision.compareDuplicates(ctx, a)
	}
	if typeSourcesEnabled(a.policy, a.language) {
		sources.compareTypes(ctx, a, s.goModules, s.webProjects)
	}
	return ctx.Err()
}

func (sources *typeSources) addJavaScript(ctx context.Context, a languageAnalysis, file review.FileSnapshot) error {
	for revision, source := range []*review.SourceSnapshot{file.Base, file.Head} {
		if source == nil || fileLinkOrBinary(file, review.Revision(revision)) {
			continue
		}
		actual, suffix := matchLanguage(source.Path)
		if actual != JavaScript || a.policy.sourceExclusion(source.Path, source) != "" || isLFSPointer(source) {
			continue
		}
		metrics, err := a.parse(ctx, source, suffix)
		if err != nil {
			return err
		}
		entry := analyzedSource{path: source.Path, language: JavaScript, metrics: metrics}
		sources.files[revision] = append(sources.files[revision], entry)
	}
	return nil
}

func isLFSPointer(source *review.SourceSnapshot) bool {
	return strings.HasPrefix(source.Content, "version https://git-lfs.github.com/spec/v1\n")
}

func fileLinkOrBinary(file review.FileSnapshot, revision review.Revision) bool {
	if revision == review.Base {
		return file.BaseIsSymlink
	}
	return file.HeadIsSymlink || file.IsBinary || file.IsLFS || file.IsSubmodule
}

func (sources *typeSources) recordAvailability(a languageAnalysis, file review.FileSnapshot) {
	if file.Operation != "A" && DetectLanguage(file.OldPath) == a.language &&
		a.policy.sourceExclusion(file.OldPath, file.Base) == "" {
		sources.recordBase(file)
	}
	if file.Operation != "D" && DetectLanguage(file.NewPath) == a.language &&
		a.policy.sourceExclusion(file.NewPath, file.Head) == "" {
		if file.Head == nil || fileLinkOrBinary(file, review.Head) {
			sources.gaps[review.Head] = append(sources.gaps[review.Head], file.NewPath)
		}
	}
}

func (sources *typeSources) recordBase(file review.FileSnapshot) {
	if file.Operation != "C" && file.Operation != "context" {
		sources.changedBase[file.OldPath] = true
	}
	if file.Base == nil || file.BaseIsSymlink || isLFSPointer(file.Base) {
		sources.gaps[review.Base] = append(sources.gaps[review.Base], file.OldPath)
	}
}

func (sources *typeSources) addContext(ctx context.Context, a languageAnalysis, extra *review.StaticContext,
	includeJS bool) error {
	type sourceKey struct{ path, digest string }
	cache := map[sourceKey]sourceMetrics{}
	for i := range extra.Sources {
		if err := ctx.Err(); err != nil {
			return err
		}
		source := &extra.Sources[i]
		actual, suffix := matchLanguage(source.Path)
		if actual != a.language && (!includeJS || actual != JavaScript) {
			continue
		}
		if a.policy.sourceExclusion(source.Path, source) != "" {
			continue
		}
		key := sourceKey{source.Path, source.Sha256}
		metrics, parsed := cache[key]
		if !parsed {
			var err error
			metrics, err = a.parse(ctx, source, suffix)
			if err != nil {
				return err
			}
			cache[key] = metrics
		}
		sources.files[source.Revision] = append(sources.files[source.Revision], analyzedSource{
			path: source.Path, language: actual, metrics: metrics,
		})
	}
	sources.addMetadata(a.language, extra)
	return nil
}

func (sources *typeSources) addMetadata(language Language, extra *review.StaticContext) {
	for _, marker := range extra.ProjectMarkers {
		sources.markers[marker.Revision] = append(sources.markers[marker.Revision], marker.Path)
	}
	for _, gap := range extra.Missing {
		if gap.Path == "" || DetectLanguage(gap.Path) == language {
			sources.gaps[gap.Revision] = append(sources.gaps[gap.Revision], gap.Path)
		}
	}
}

func (sources typeSources) compareTypes(ctx context.Context, a languageAnalysis, modules [2]goModuleIndex, webProjects [2]webProject) {
	language, policy := a.language, a.policy
	var indexes [2]typeSourceIndex
	for rev, files := range sources.files {
		index := indexTypes(ctx, language, files, sources.markers[rev], sources.gaps[rev])
		if language == TypeScript || language == JavaScript {
			index.webProject = webProjects[rev]
			index.indexWebGlobals()
		}
		if language == Go {
			index.goModuleRoots = modules[rev]
			index.goModules = modules[rev].externalEvidence()
			index.goImports = modules[rev].importScopes(index.files)
		}
		indexes[rev] = index
	}
	base, head := indexes[review.Base], indexes[review.Head]
	if language == Java && policy.Rule(language, MaxBooleanParameters).Enabled {
		base.resolveJavaLambdaTypes(ctx, a.before)
		head.resolveJavaLambdaTypes(ctx, a.after)
	}
	if policy.Rule(language, MaxBooleanParameters).Enabled &&
		(language == CSharp || language == TypeScript || language == Rust) {
		base.resolveBooleanReferences(ctx, a.before)
		head.resolveBooleanReferences(ctx, a.after)
	}
	if typesEnabled(policy, language) {
		head.compare(ctx, base, policy, a.results)
	}
}
