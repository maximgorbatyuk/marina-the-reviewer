package staticanalysis

import (
	"context"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit/grammars/javascript"
)

func parseJavaScriptMetrics(ctx context.Context, source *review.SourceSnapshot, suffix string) (sourceMetrics, error) {
	return parseWebMetrics(ctx, source, javascript.Language(), false, suffix == ".cjs")
}
