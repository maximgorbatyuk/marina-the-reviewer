package staticanalysis

import (
	"context"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit/grammars/javascript"
)

func parseJavaScriptMetrics(ctx context.Context, source *review.SourceSnapshot, suffix string) (sourceMetrics, error) {
	return parseWebSource(ctx, source, suffix, JavaScript, jsxUnknown)
}

func parseWebSource(ctx context.Context, source *review.SourceSnapshot, suffix string, language Language, runtime jsxRuntime) (sourceMetrics, error) {
	if language == TypeScript {
		return parseTypeScriptSource(ctx, source, suffix, runtime)
	}
	return parseWebMetrics(ctx, source, javascript.Language(), false, suffix == ".cjs", runtime)
}
