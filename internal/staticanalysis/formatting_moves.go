package staticanalysis

import (
	"context"
	"slices"
)

func (s Selection) hasCrossFileFormattingCandidates(ctx context.Context, policy Policy, language Language) bool {
	if !slices.ContainsFunc([]RuleID{MaxLineLength, TrailingWhitespace, MaxConsecutiveBlankLines}, func(id RuleID) bool {
		return policy.Rule(language, id).Enabled
	}) {
		return false
	}
	addedPath, removedPath := "", ""
	for _, file := range s.snapshot.Files {
		if ctx.Err() != nil {
			return false
		}
		if file.Operation == "context" || DetectLanguage(file.NewPath) != language && DetectLanguage(file.OldPath) != language {
			continue
		}
		for _, hunk := range file.Hunks {
			for _, line := range hunk.Lines {
				if len(line) == 0 {
					continue
				}
				switch line[0] {
				case '+':
					if removedPath != "" && file.NewPath != removedPath {
						return true
					}
					if addedPath == "" {
						addedPath = file.NewPath
					}
				case '-':
					if addedPath != "" && file.OldPath != addedPath {
						return true
					}
					if removedPath == "" {
						removedPath = file.OldPath
					}
				}
			}
		}
	}
	return false
}

type formattingMoveSource struct {
	lines    []textLine
	used     []bool
	complete bool
}

func (source formattingMoveSource) claim(before, head Range) (textMove, bool) {
	if !source.complete {
		return textMove{head: head, uncertain: true}, true
	}
	start, end := textRangeLines(before, len(source.lines))
	if start >= end || slices.Contains(source.used[start:end], true) {
		return textMove{}, false
	}
	for i := start; i < end; i++ {
		source.used[i] = true
	}
	return textMove{head: head, before: source.lines[start:end]}, true
}

type formattingMoveCache struct {
	content map[string]string
	parsed  map[string]formattingMoveSource
}

func (cache formattingMoveCache) read(ctx context.Context, path string) (formattingMoveSource, error) {
	source, ok := cache.parsed[path]
	if ok {
		return source, nil
	}
	lines, complete, err := physicalTextLines(ctx, cache.content[path])
	if err != nil {
		return formattingMoveSource{}, err
	}
	source = formattingMoveSource{lines, make([]bool, len(lines)), complete}
	cache.parsed[path] = source
	return source, nil
}

func collectFormattingMoves(ctx context.Context, before, after []analyzedSource,
	matches []functionMatch, results map[string]structuralFileResult,
) {
	cache := formattingMoveCache{
		content: make(map[string]string, len(before)),
		parsed:  map[string]formattingMoveSource{},
	}
	for _, prior := range before {
		cache.content[prior.path] = prior.metrics.duplicateContent
	}
	predecessors := make(map[string]string, len(after))
	for _, head := range after {
		predecessors[head.path] = head.predecessor
	}
	for _, match := range matches {
		if ctx.Err() != nil {
			return
		}
		if match.function.duplicateSynthetic || match.before == nil || match.beforePath == predecessors[match.file] {
			continue
		}
		source, err := cache.read(ctx, match.beforePath)
		if err != nil {
			return
		}
		if move, ok := source.claim(match.before.position, match.function.position); ok {
			result := results[match.file]
			result.textMoves = append(result.textMoves, move)
			results[match.file] = result
		}
	}
	collectAmbiguousFormattingMoves(ctx, matches, results)
}

func collectAmbiguousFormattingMoves(
	ctx context.Context, matches []functionMatch, results map[string]structuralFileResult,
) {
	for _, match := range matches {
		if ctx.Err() != nil {
			return
		}
		if match.ambiguous && !match.function.duplicateSynthetic {
			result := results[match.file]
			result.textMoves = append(result.textMoves, textMove{head: match.function.position, uncertain: true})
			results[match.file] = result
		}
	}
}
