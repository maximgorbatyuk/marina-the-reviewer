package staticanalysis

import (
	"context"
	"maps"
	"slices"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type duplicateSourceIndex struct {
	files, literals [2][]*duplicateFile
	incomplete      bool
	literalMissing  bool
	literalFallback bool
	literalLimit    string
}

type duplicateSourcePair struct {
	base, head int
}

func indexDuplicateSources(ctx context.Context, language Language, sources [2][]analyzedSource,
	includeLiterals bool) duplicateSourceIndex {
	pairs := sharedDuplicateSources(language, sources)
	index := newDuplicateSourceIndex(sources, includeLiterals)
	remaining := index.addUnique(ctx, language, sources, pairs)
	index.addShared(ctx, sources, pairs, remaining)
	for revision := range index.files {
		removeMissing := func(file *duplicateFile) bool { return file == nil }
		index.files[revision] = slices.DeleteFunc(index.files[revision], removeMissing)
		index.literals[revision] = slices.DeleteFunc(index.literals[revision], removeMissing)
	}
	return index
}

func newDuplicateSourceIndex(sources [2][]analyzedSource, includeLiterals bool) duplicateSourceIndex {
	var index duplicateSourceIndex
	for revision, entries := range sources {
		index.files[revision] = make([]*duplicateFile, len(entries))
		if includeLiterals {
			index.literals[revision] = make([]*duplicateFile, len(entries))
		}
	}
	return index
}

func (index *duplicateSourceIndex) addUnique(ctx context.Context, language Language, sources [2][]analyzedSource,
	pairs []duplicateSourcePair) int {
	shared := [2]map[int]bool{make(map[int]bool, len(pairs)), make(map[int]bool, len(pairs))}
	for _, pair := range pairs {
		shared[review.Base][pair.base], shared[review.Head][pair.head] = true, true
	}
	remaining := 0
	for revision, entries := range sources {
		remaining += index.addRevision(ctx, language, review.Revision(revision), entries, shared[revision])
	}
	return remaining
}

func (index *duplicateSourceIndex) addRevision(ctx context.Context, language Language, revision review.Revision,
	entries []analyzedSource, shared map[int]bool) int {
	available := maxDuplicateTokens
	for i, source := range entries {
		if ctx.Err() != nil {
			return available
		}
		if source.language == language && !shared[i] {
			available -= index.add(ctx, revision, i, source, available)
		}
	}
	return available
}

func sharedDuplicateSources(language Language, sources [2][]analyzedSource) []duplicateSourcePair {
	byPath := make(map[string]int, len(sources[review.Head]))
	for i, source := range sources[review.Head] {
		metrics := source.metrics
		if source.language != language || source.report || !metrics.complete || len(metrics.duplicateTokens) == 0 {
			continue
		}
		if source.predecessor == "" || source.predecessor == source.path {
			byPath[source.path] = i
		}
	}
	var pairs []duplicateSourcePair
	for i, source := range sources[review.Base] {
		head, found := byPath[source.path]
		if !found || source.language != language || !source.metrics.complete {
			continue
		}
		if sameDuplicateSource(source.metrics, sources[review.Head][head].metrics) {
			pairs = append(pairs, duplicateSourcePair{i, head})
			delete(byPath, source.path)
		}
	}
	return pairs
}

func sameDuplicateSource(base, head sourceMetrics) bool {
	if base.duplicateTokenLimited || head.duplicateTokenLimited {
		return false
	}
	return base.duplicateContent == head.duplicateContent && slices.Equal(base.duplicateTokens, head.duplicateTokens) &&
		maps.Equal(base.duplicateBoundaries, head.duplicateBoundaries)
}

func (index *duplicateSourceIndex) add(ctx context.Context, revision review.Revision, i int,
	source analyzedSource, remaining int) int {
	metrics := source.metrics
	index.literalLimit = firstDuplicateReason(index.literalLimit, metrics.duplicateLiteralReason)
	if !metrics.complete {
		index.incomplete, index.literalMissing = true, true
		return 0
	}
	if !metrics.duplicateTokenLimited && len(metrics.duplicateTokens) <= remaining {
		if file := newDuplicateFile(ctx, source); file != nil {
			file.indexDuplicateCallables(ctx)
			index.files[revision][i] = file
			index.setLiteralFile(revision, i, file)
			return len(file.tokens)
		}
	}
	index.incomplete = true
	if index.literals[revision] != nil && ctx.Err() == nil {
		file := newDuplicatePositionFile(ctx, source)
		file.literalOnly = metrics.duplicateTokenLimited || !validLiteralTokens(ctx, metrics)
		file.indexDuplicateCallables(ctx)
		index.setLiteralFile(revision, i, file)
		index.literalFallback = true
	}
	return 0
}

func (index *duplicateSourceIndex) setLiteralFile(revision review.Revision, i int, file *duplicateFile) {
	if index.literals[revision] != nil {
		index.literals[revision][i] = file
	}
}

func validLiteralTokens(ctx context.Context, metrics sourceMetrics) bool {
	end := 0
	for _, token := range metrics.duplicateTokens {
		if ctx.Err() != nil || !validDuplicateToken(token, end, len(metrics.duplicateContent)) {
			return false
		}
		end = token.end
	}
	return true
}

func (index *duplicateSourceIndex) addShared(
	ctx context.Context, sources [2][]analyzedSource, pairs []duplicateSourcePair, remaining int,
) {
	// Each revision reserves its own allowance before paying for shared token indexes.
	for _, pair := range pairs {
		if ctx.Err() != nil {
			return
		}
		remaining -= index.add(ctx, review.Base, pair.base, sources[review.Base][pair.base], remaining)
		base := index.files[review.Base][pair.base]
		if base == nil && index.literals[review.Base] != nil {
			base = index.literals[review.Base][pair.base]
		}
		if base == nil {
			continue
		}
		source := sources[review.Head][pair.head]
		index.literalLimit = firstDuplicateReason(index.literalLimit, source.metrics.duplicateLiteralReason)
		head := *base
		head.indexDuplicateRevision(ctx, source)
		head.indexDuplicateCallables(ctx)
		if index.files[review.Base][pair.base] != nil {
			index.files[review.Head][pair.head] = &head
		}
		index.setLiteralFile(review.Head, pair.head, &head)
	}
}

func (file *duplicateFile) indexDuplicateRevision(ctx context.Context, source analyzedSource) {
	file.source = source
	file.project, file.callables = nil, nil
	if source.predecessor != "" {
		file.project = symbolLineMap(ctx, source.hunks, false)
	}
}
