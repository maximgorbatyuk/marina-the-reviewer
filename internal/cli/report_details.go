package cli

import (
	"math"
	"strings"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/ai"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type htmlReviewDetails struct {
	RunID, Target, Version, StartedAt string
	Duration                          string
	CheckedBlocks, RejectedItems      int
	Prompts                           []string
	Attempts                          []htmlReviewAttempt
	Totals                            htmlTokenCounts
	PartialUsage                      bool
}

type htmlReviewAttempt struct {
	Model, Profile, Role, Phase, Outcome string
	Number                               int
	Duration                             string
	Tokens                               htmlTokenCounts
}

type htmlTokenCounts struct {
	Input, Output, Total *int64
}

func newHTMLReviewDetails(snapshot review.Snapshot, result engine.Result, run engine.RunDetails) htmlReviewDetails {
	details := htmlReviewDetails{
		RunID:         result.RunID,
		Target:        snapshot.StartSha,
		Version:       result.Producer.Version,
		CheckedBlocks: len(result.Result.CheckedBlockIDs),
		RejectedItems: result.Result.RejectedItemCount,
		Prompts:       run.SystemPrompts,
		Duration:      "Unavailable",
	}
	if !run.StartedAt.IsZero() {
		details.StartedAt = run.StartedAt.UTC().Format(time.DateTime) + " UTC"
		if !run.FinishedAt.IsZero() && !run.FinishedAt.Before(run.StartedAt) {
			details.Duration = run.FinishedAt.Sub(run.StartedAt).Round(time.Millisecond).String()
		}
	}
	for _, attempt := range result.Attempts {
		tokens := htmlUsage(attempt.Usage)
		details.Attempts = append(details.Attempts, htmlReviewAttempt{
			Model: attempt.Model, Profile: attempt.Provider, Role: attempt.Role,
			Phase: attempt.Phase, Outcome: strings.ReplaceAll(attempt.Code, "_", " "), Tokens: tokens,
			Number: attempt.Number, Duration: (time.Duration(attempt.ElapsedMilliseconds) * time.Millisecond).String(),
		})
		if !details.Totals.add(tokens) {
			details.PartialUsage = true
		}
	}
	return details
}

func htmlUsage(usage ai.Usage) htmlTokenCounts {
	count := func(n *int) *int64 {
		if n == nil || *n < 0 {
			return nil
		}
		value := int64(*n)
		return &value
	}
	tokens := htmlTokenCounts{Input: count(usage.InputTokens), Output: count(usage.OutputTokens), Total: count(usage.TotalTokens)}
	if tokens.Total == nil && tokens.Input != nil && tokens.Output != nil && *tokens.Input <= math.MaxInt64-*tokens.Output {
		total := *tokens.Input + *tokens.Output
		tokens.Total = &total
	}
	return tokens
}

func (counts *htmlTokenCounts) add(tokens htmlTokenCounts) bool {
	complete := true
	for _, metric := range []struct {
		sum   **int64
		value *int64
	}{
		{&counts.Input, tokens.Input},
		{&counts.Output, tokens.Output},
		{&counts.Total, tokens.Total},
	} {
		switch {
		case metric.value == nil:
			complete = false
		case *metric.sum == nil:
			value := *metric.value
			*metric.sum = &value
		case **metric.sum > math.MaxInt64-*metric.value:
			complete = false
		default:
			**metric.sum += *metric.value
		}
	}
	return complete
}
