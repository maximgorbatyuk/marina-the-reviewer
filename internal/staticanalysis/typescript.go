package staticanalysis

import (
	"context"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit/grammars/typescript/tsx"
	"github.com/xo/transit/grammars/typescript/typescript"
)

func parseTypeScriptMetrics(ctx context.Context, source *review.SourceSnapshot, suffix string) (sourceMetrics, error) {
	if suffix == ".tsx" {
		return parseWebMetrics(ctx, source, tsx.Language(), true, false)
	}
	return parseWebMetrics(ctx, source, typescript.Language(), true, suffix == ".cts")
}
