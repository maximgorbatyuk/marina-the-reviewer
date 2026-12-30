package staticanalysis

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type parsingCancellation struct {
	context.Context
	cancel context.CancelFunc
	checks int
}

func (p *parsingCancellation) Err() error {
	p.checks--
	if p.checks == 0 {
		p.cancel()
	}
	return p.Context.Err()
}

func TestStaticCancellationDuringGoAnalysis(t *testing.T) {
	source := &review.SourceSnapshot{Path: "large.go", Content: "package sample\nfunc change(n int) int {\n" +
		strings.Repeat("n += 1\n", 1600) + "return n\n}\n"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	inProgress := &parsingCancellation{Context: ctx, cancel: cancel, checks: 128}
	if _, err := parseGoMetrics(inProgress, source); !errors.Is(err, context.Canceled) {
		t.Fatalf("analysis did not observe cancellation during the walk: %v", err)
	}
	result, err := parseGoMetrics(t.Context(), source)
	if err != nil || !result.complete || result.codeLines < 1600 {
		t.Fatalf("uncancelled retry did not finish the same source: complete=%t lines=%d error=%v", result.complete, result.codeLines, err)
	}
}
