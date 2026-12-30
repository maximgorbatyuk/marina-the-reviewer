package staticanalysis

import (
	"context"
	"maps"
	"slices"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func withGoContext(ctx context.Context, selection Selection) Selection {
	if selection.context == nil {
		return selection
	}
	supplement := *selection.context
	supplement.Sources = nil
	pairs := map[string][2]*review.SourceSnapshot{}
	for i := range selection.context.Sources {
		if ctx.Err() != nil {
			return selection
		}
		source := &selection.context.Sources[i]
		if DetectLanguage(source.Path) != Go {
			supplement.Sources = append(supplement.Sources, *source)
			continue
		}
		pair := pairs[source.Path]
		pair[source.Revision] = source
		pairs[source.Path] = pair
	}
	if len(pairs) == 0 {
		return selection
	}
	selection.snapshot.Files = joinGoContext(ctx, selection.snapshot.Files, pairs)
	selection.context = &supplement
	return selection
}

// An unchanged source must be checked against each revision's package declarations.
func joinGoContext(
	ctx context.Context, original []review.FileSnapshot, pairs map[string][2]*review.SourceSnapshot,
) []review.FileSnapshot {
	files := slices.Clone(original)
	contextFiles := map[string]int{}
	for i, file := range original {
		if ctx.Err() != nil {
			return original
		}
		if file.Operation == "context" && file.OldPath == file.NewPath {
			contextFiles[file.OldPath] = i
		}
		supplyPinnedGoContext(pairs, file.Base)
		supplyPinnedGoContext(pairs, file.Head)
	}
	for _, path := range slices.Sorted(maps.Keys(pairs)) {
		if ctx.Err() != nil {
			return original
		}
		pair := pairs[path]
		if i, exists := contextFiles[path]; exists {
			files[i].Base, files[i].Head = pair[review.Base], pair[review.Head]
		} else {
			files = append(files, review.FileSnapshot{
				OldPath: path, NewPath: path, Operation: "context",
				Base: pair[review.Base], Head: pair[review.Head],
			})
		}
	}
	return files
}

func supplyPinnedGoContext(pairs map[string][2]*review.SourceSnapshot, source *review.SourceSnapshot) {
	if source == nil {
		return
	}
	if pair, exists := pairs[source.Path]; exists {
		pair[source.Revision] = source
		pairs[source.Path] = pair
	}
}
