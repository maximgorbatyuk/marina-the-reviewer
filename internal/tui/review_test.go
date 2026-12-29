package tui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestInteractiveReviewSelection(t *testing.T) {
	m := testModel(t)
	config := []byte(`{"version":1,"routing":{"primary":"local"},"profiles":{"local":{"baseUrl":"http://127.0.0.1:1","model":"fake","contextLength":65536}}}`)
	if err := os.WriteFile(m.path, config, 0600); err != nil {
		t.Fatal(err)
	}
	m.openReview()
	base := review.Branch{Name: "main", Ref: "refs/heads/main", SHA: strings.Repeat("a", 40)}
	head := review.Branch{Name: "work", Ref: "refs/heads/work", SHA: strings.Repeat("b", 40), Current: true}
	m.Update(reviewBranchesLoaded{id: m.review.id, root: "/repo", branches: []review.Branch{base, head}})
	if m.screen != reviewHeadScreen || m.pickerSelected != 1 {
		t.Fatal("current branch not selected")
	}
	m.Update(key(tea.KeyEnter, ""))
	if m.screen != reviewBaseScreen || m.review.head != head {
		t.Fatal("head not selected")
	}
	m.Update(tea.PasteMsg{Content: "main"})
	if len(m.reviewChoices()) != 1 {
		t.Fatal("paste did not filter branches")
	}
	m.Update(key(tea.KeyEnter, ""))
	if m.screen != reviewConfirmScreen || m.review.base != base || m.review.head != head || m.review.cancel != nil {
		t.Fatal("branch selection changed a pinned revision or started review before confirmation")
	}
	m.Update(key(tea.KeyEsc, ""))
	if m.screen != reviewBaseScreen || m.review.cancel != nil {
		t.Fatal("escape did not leave confirmation without starting review")
	}
	m.Update(key(tea.KeyEsc, ""))
	if m.screen != reviewHeadScreen {
		t.Fatal("escape did not return to head")
	}
}

func TestInteractiveReviewRunsOnConfirmedCommits(t *testing.T) {
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		options := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.autocrlf=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}
		cmd := exec.CommandContext(t.Context(), "git", append(options, args...)...)
		cmd.Dir = repo
		for _, value := range os.Environ() {
			if !strings.HasPrefix(value, "GIT_") {
				cmd.Env = append(cmd.Env, value)
			}
		}
		cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	commit := func(value string) {
		t.Helper()
		source := "package example\nfunc value() string { return " + value + " }\n"
		if err := os.WriteFile(filepath.Join(repo, "sample.go"), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "sample.go")
		git("commit", "-qm", "fixture")
	}
	git("init", "--initial-branch=main", "-q")
	commit(`"base"`)
	git("checkout", "-qb", "work")
	commit(`"confirmed"`)

	type submittedReview struct {
		BaseSHA string `json:"baseSha"`
		HeadSHA string `json:"headSha"`
		Batch   struct {
			Blocks []struct {
				ID     string           `json:"id"`
				Before review.CodeSlice `json:"before"`
				After  review.CodeSlice `json:"after"`
			} `json:"blocks"`
		} `json:"batch"`
	}
	var submitted atomic.Pointer[submittedReview]
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if len(request.Messages) < 2 {
			t.Error("provider request has no user message")
			http.Error(w, "missing message", http.StatusBadRequest)
			return
		}
		var input submittedReview
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil {
			t.Error(err)
			http.Error(w, "invalid user message", http.StatusBadRequest)
			return
		}
		submitted.Store(&input)
		ids := make([]string, 0, len(input.Batch.Blocks))
		for _, block := range input.Batch.Blocks {
			ids = append(ids, block.ID)
		}
		response, err := json.Marshal(map[string]any{"checkedBlockIds": ids, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": []any{}})
		if err == nil {
			err = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(response)}, "finish_reason": "stop"}}})
		}
		if err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	t.Setenv("MTR_TEST_TUI_KEY", "synthetic-test-key")
	config := `{"version":1,"routing":{"primary":"local"},"profiles":{"local":{"baseUrl":"` + server.URL + `","model":"fake","apiKeyEnv":"MTR_TEST_TUI_KEY","contextLength":65536}}}`
	configPath := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(configPath, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	t.Chdir(repo)
	m := newModel(ctx, configPath)
	loadBranches := m.openReview()
	m.Update(loadBranches())
	m.Update(key(tea.KeyEnter, ""))
	m.Update(tea.PasteMsg{Content: "main"})
	m.Update(key(tea.KeyEnter, ""))
	if m.screen != reviewConfirmScreen || m.review.head.Name != "work" || m.review.base.Name != "main" || calls.Load() != 0 {
		t.Fatalf("review did not reach confirmation before submitting: %s", m.notice)
	}
	headSHA, baseSHA := m.review.head.SHA, m.review.base.SHA
	git("update-ref", "refs/heads/main", headSHA)
	commit(`"advanced"`)
	_, command := m.Update(key(tea.KeyEnter, ""))
	if command == nil {
		t.Fatal("confirming review did not start the worker")
	}
	deferred, ok := command().(tea.BatchMsg)
	if !ok || len(deferred) == 0 {
		t.Fatal("confirming review did not return its worker command")
	}
	var finished reviewFinished
	for _, next := range deferred {
		if finished, ok = next().(reviewFinished); ok {
			break
		}
	}
	if !ok || finished.err != nil || finished.empty || finished.result.Status != "complete" || calls.Load() != 1 {
		t.Fatalf("confirmed review did not complete with one request: %v, count=%d", finished.err, calls.Load())
	}
	input := submitted.Load()
	if input == nil || input.HeadSHA != headSHA || input.BaseSHA != baseSHA {
		t.Fatal("provider request did not use the confirmed commits")
	}
	for _, block := range input.Batch.Blocks {
		if block.Before.Path == "sample.go" && block.After.Path == "sample.go" &&
			strings.Contains(block.Before.Content, `return "base"`) &&
			strings.Contains(block.After.Content, `return "confirmed"`) {
			return
		}
	}
	t.Fatal("provider request did not use the confirmed source")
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
