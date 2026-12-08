package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestInteractiveReviewSelection(t *testing.T) {
	m := testModel(t)
	m.openReview()
	m.Update(reviewBranchesLoaded{id: m.review.id, root: "/repo", branches: []review.Branch{{Name: "main", Ref: "refs/heads/main", SHA: strings.Repeat("a", 40)}, {Name: "work", Ref: "refs/heads/work", SHA: strings.Repeat("b", 40), Current: true}}})
	if m.screen != reviewHeadScreen || m.pickerSelected != 1 {
		t.Fatal("current branch not selected")
	}
	m.Update(key(tea.KeyEnter, ""))
	if m.screen != reviewBaseScreen || m.review.head.Name != "work" {
		t.Fatal("head not selected")
	}
	m.Update(tea.PasteMsg{Content: "main"})
	if len(m.reviewChoices()) != 1 {
		t.Fatal("paste did not filter branches")
	}
	m.Update(key(tea.KeyEsc, ""))
	if m.screen != reviewHeadScreen {
		t.Fatal("escape did not return to head")
	}
}

func TestInteractiveReviewReasoningAndStaleMessages(t *testing.T) {
	m := testModel(t)
	m.screen = reviewRunningScreen
	m.review.id = 2
	m.review.stage = "request primary model attempt 1"
	m.review.progress = &reviewProgressBuffer{}
	m.review.done = make(chan struct{})
	m.review.progress.publish(engine.Progress{Stage: "reasoning", Text: "live reasoning"})
	m.Update(reviewTick{id: 1})
	if m.review.reasoning != "" {
		t.Fatal("superseded tick refreshed active review")
	}
	m.Update(reviewTick{id: 2})
	m.Update(key('t', "t"))
	if !strings.Contains(m.View().Content, "live reasoning") || strings.Contains(m.View().Content, "stale") {
		t.Fatal("incorrect reasoning displayed")
	}
	m.Update(key('t', "t"))
	if !strings.Contains(m.View().Content, "request primary model") {
		t.Fatal("progress metadata was replaced")
	}
}

func TestReviewReportPartialAndDeletedLine(t *testing.T) {
	m := testModel(t)
	m.screen = reviewRunningScreen
	m.review.id = 4
	m.review.head = review.Branch{Name: "head"}
	m.review.base = review.Branch{Name: "base"}
	line := 7
	m.receiveReviewFinished(reviewFinished{id: 4, result: engine.Result{Kind: "ReviewResult", Status: "partial", Result: review.BatchResult{Findings: []review.Finding{{Severity: 2, Title: "Deleted issue", FilePath: "old.go", OldLine: &line, Message: "first\nsecond", Evidence: `[{"quote":"\u001b[31mevidence\u001b[0m"}]`}}, Limitations: []string{"incomplete coverage"}}}})
	content := m.viewer.GetContent()
	for _, expected := range []string{"partial", "Error: Deleted issue", "old.go:7 (old line)", "first\nsecond", "evidence", "incomplete coverage"} {
		if !strings.Contains(content, expected) {
			t.Fatalf("missing %q in %q", expected, content)
		}
	}
	if strings.Contains(content, "\x1b") {
		t.Fatal("report contains terminal controls")
	}
}

func TestInteractiveReviewIgnoresSupersededBranchLoad(t *testing.T) {
	m := testModel(t)
	old := m.openReview()
	m.Update(key(tea.KeyEsc, ""))
	latest := m.openReview()
	fresh, ok := latest().(reviewBranchesLoaded)
	if !ok {
		t.Fatal("expected branch listing result")
	}
	fresh.root = "/fresh"
	fresh.err = nil
	fresh.branches = []review.Branch{{Name: "fresh"}}
	m.Update(fresh)
	m.Update(old())
	if m.review.root != "/fresh" || len(m.review.branches) != 1 || m.review.branches[0].Name != "fresh" {
		t.Fatal("superseded branch listing replaced current branches")
	}
}

func TestInteractiveReviewKeepsProgressUntilReasoningArrives(t *testing.T) {
	m := testModel(t)
	m.screen = reviewRunningScreen
	m.review.stage = "Waiting for provider"
	m.Update(key('t', "t"))
	if !strings.Contains(m.View().Content, "Waiting for provider") {
		t.Fatal("reasoning toggle hid progress before any reasoning was available")
	}
}

func TestInteractiveReviewReasoningCapsAtRuneBoundaryAndPreservesScroll(t *testing.T) {
	m := testModel(t)
	m.screen = reviewRunningScreen
	m.review.showReasoning = true
	m.review.id = 1
	m.review.progress = &reviewProgressBuffer{}
	m.review.progress.publish(engine.Progress{Stage: "reasoning", Text: strings.Repeat("界", 11000)})
	m.Update(reviewTick{id: 1})
	if !utf8.ValidString(m.review.reasoning) || len(m.review.reasoning) > 32768 {
		t.Fatal("preview cap produced invalid UTF-8")
	}
	m.review.progress.publish(engine.Progress{Stage: "reasoning", Text: strings.Repeat("\nmore", 50)})
	m.Update(reviewTick{id: 1})
	m.viewer.GotoTop()
	m.review.progress.publish(engine.Progress{Stage: "reasoning", Text: "continued"})
	m.Update(reviewTick{id: 1})
	if !m.viewer.AtTop() {
		t.Fatal("new reasoning moved the viewer while reading older text")
	}
}

func TestInteractiveReviewReportDoesNotReferToTransientJournal(t *testing.T) {
	m := testModel(t)
	m.screen = reviewRunningScreen
	m.review.reasoning = "private preview"
	m.review.showReasoning = true
	m.receiveReviewFinished(reviewFinished{result: engine.Result{Kind: "ReviewResult", Status: "partial"}, err: engine.ErrIncompleteReview})
	if text := m.viewer.GetContent(); strings.Contains(text, "journal") || !strings.Contains(text, "Coverage is incomplete.") {
		t.Fatalf("wrong report: %q", text)
	}
	if m.review.reasoning != "" || m.review.showReasoning {
		t.Fatal("finished review retained the preview")
	}
}

func TestInteractiveReviewProgressRetainsResetDuringFlood(t *testing.T) {
	var b reviewProgressBuffer
	b.publish(engine.Progress{Stage: "request", Attempt: 1})
	for range 100 {
		b.publish(engine.Progress{Stage: "reasoning", Text: "old reasoning "})
	}
	b.publish(engine.Progress{Stage: "request", Attempt: 2})
	b.publish(engine.Progress{Stage: "reasoning", Text: "latest reasoning"})
	b.publish(engine.Progress{Stage: "validate", Attempt: 2})
	stage, reasoning, reset := b.snapshot()
	if !reset || stage.Stage != "validate" || stage.Attempt != 2 || reasoning != "latest reasoning" {
		t.Fatalf("unexpected progress after retry: %+v %q %t", stage, reasoning, reset)
	}
}

func TestInteractiveReviewTempDirectoryOutsideWorktree(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", root)
	dir, err := reviewTempDir(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if strings.HasPrefix(dir, root+string(filepath.Separator)) {
		t.Fatal("temporary run directory is inside the reviewed repository")
	}
}

func TestInteractiveReviewReportEmptyAndZeroBlocks(t *testing.T) {
	for _, tc := range []struct {
		name     string
		finished reviewFinished
		want     []string
	}{
		{"empty diff", reviewFinished{empty: true}, []string{"Empty diff."}},
		{"zero blocks", reviewFinished{result: engine.Result{Kind: "ReviewResult", Status: "complete", Result: review.BatchResult{Limitations: []string{"A long explanation of why no blocks could be checked by the provider."}}}}, []string{"Checked blocks: 0", "No findings.", "Limitation:"}},
		{"error", reviewFinished{err: errors.New("planning failed")}, []string{"planning failed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := testModel(t)
			m.Update(tea.WindowSizeMsg{Width: 24, Height: 10})
			m.screen = reviewRunningScreen
			m.receiveReviewFinished(tc.finished)
			for _, text := range tc.want {
				if !strings.Contains(m.viewer.GetContent(), text) {
					t.Fatalf("missing %q from report", text)
				}
			}
			for _, line := range strings.Split(m.viewer.View(), "\n") {
				if ansi.StringWidth(line) > m.viewer.Width() {
					t.Fatalf("report line overflowed narrow viewer: %q", line)
				}
			}
		})
	}
}

func TestInteractiveReviewConfirmationShowsPinnedSHAsInNarrowTerminal(t *testing.T) {
	m := testModel(t)
	m.Update(tea.WindowSizeMsg{Width: 24, Height: 20})
	m.screen = reviewConfirmScreen
	m.review.head = review.Branch{Name: strings.Repeat("head-", 8), SHA: strings.Repeat("a", 40)}
	m.review.base = review.Branch{Name: strings.Repeat("base-", 8), SHA: strings.Repeat("b", 40)}
	view := m.View().Content
	for _, text := range []string{"aaaaaaaa", "bbbbbbbb"} {
		if !strings.Contains(view, text) {
			t.Fatalf("pinned SHA %q is clipped: %q", text, view)
		}
	}
}
