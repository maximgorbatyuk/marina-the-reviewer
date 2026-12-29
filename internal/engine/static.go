package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

// ErrStaticConfiguration distinguishes invalid local settings from analysis failures.
var ErrStaticConfiguration = errors.New("static analysis configuration")

// RunStatic validates the pinned source before reading the caller's local policy.
func RunStatic(ctx context.Context, snapshot review.Snapshot, cwd string) (staticanalysis.Result, error) {
	selection, err := staticanalysis.Select(ctx, snapshot)
	if err != nil {
		return staticanalysis.Result{}, err
	}
	var policy staticanalysis.Policy
	if selection.NeedsPolicy() {
		policy, err = staticanalysis.LoadPolicy(cwd)
		if err != nil {
			return staticanalysis.Result{}, fmt.Errorf("%w: %w", ErrStaticConfiguration, err)
		}
	}
	return selection.Analyze(ctx, policy)
}
