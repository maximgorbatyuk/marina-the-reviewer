package tui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type reviewState struct {
	root          string
	branches      []review.Branch
	head, base    review.Branch
	mode          int
	cancel        context.CancelFunc
	id            uint64
	progress      *reviewProgressBuffer
	done          chan struct{}
	started       time.Time
	stage         string
	reasoning     string
	showReasoning bool
}
type reviewBranchesLoaded struct {
	id       uint64
	root     string
	branches []review.Branch
	err      error
}
type reviewFinished struct {
	id     uint64
	result engine.Result
	static *engine.StaticStage
	err    error
	empty  bool
}
type reviewTick struct{ id uint64 }

var reviewModes = [...]struct {
	value engine.ReviewMode
	label string
}{
	{engine.ModeAll, "Static + AI"},
	{engine.ModeStatic, "Static only"},
	{engine.ModeAI, "AI only"},
}

type reviewProgressBuffer struct {
	mu        sync.Mutex
	stage     engine.Progress
	reasoning string
	reset     bool
}

func (b *reviewProgressBuffer) publish(event engine.Progress) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if event.Stage != "reasoning" {
		b.stage = event
		if event.Stage == "request" {
			b.reasoning = ""
			b.reset = true
		}
		return
	}
	const limit = 32768
	text := event.Text
	if len(text) < limit {
		text = b.reasoning + text
	}
	if start := len(text) - limit; start > 0 {
		for !utf8.RuneStart(text[start]) {
			start++
		}
		text = text[start:]
	}
	b.reasoning = text
}

func (b *reviewProgressBuffer) snapshot() (engine.Progress, string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	reset := b.reset
	b.reset = false
	return b.stage, b.reasoning, reset
}

func reviewClock(id uint64) tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(time.Time) tea.Msg { return reviewTick{id} })
}

func safeReviewText(value string) string {
	lines := strings.Split(ansi.Strip(value), "\n")
	for i := range lines {
		lines[i] = safeText(lines[i])
	}
	return strings.Join(lines, "\n")
}

func (m *model) openReview() tea.Cmd {
	m.review.id++
	id, ctx, cwd := m.review.id, m.ctx, m.cwd
	m.pickerSelected = 0
	m.review.branches = nil
	m.review.mode = 0
	m.screen = reviewHeadScreen
	m.query.SetValue("")
	m.query.Focus()
	m.notice = "Loading Git branches..."
	return func() tea.Msg {
		if cwd == "" {
			return reviewBranchesLoaded{id: id, err: errors.New("initial working directory is unavailable")}
		}
		root, branches, err := review.ListReviewBranches(ctx, cwd)
		return reviewBranchesLoaded{id, root, branches, err}
	}
}
func (m *model) receiveReviewBranches(msg reviewBranchesLoaded) {
	if m.screen != reviewHeadScreen || msg.id != m.review.id {
		return
	}
	m.review.root, m.review.branches = msg.root, msg.branches
	m.notice = ""
	if msg.err != nil {
		m.notice = safeText(msg.err.Error())
		return
	}
	if len(msg.branches) == 0 {
		m.notice = "No branches with commits in this repository."
	}
	for i, b := range msg.branches {
		if b.Current {
			m.pickerSelected = i
			break
		}
	}
}
func (m *model) reviewChoices() []review.Branch {
	var out []review.Branch
	for _, b := range m.review.branches {
		if strings.Contains(strings.ToLower(b.Name), strings.ToLower(m.query.Value())) {
			out = append(out, b)
		}
	}
	return out
}
func (m *model) cancelReview() {
	if m.review.cancel != nil {
		m.review.cancel()
		m.review.cancel = nil
	}
}
func (m *model) updateReview(msg tea.Msg, key string) tea.Cmd {
	switch m.screen {
	case reviewHeadScreen, reviewBaseScreen:
		choices := m.reviewChoices()
		switch key {
		case "esc":
			if m.screen == reviewBaseScreen {
				m.screen = reviewHeadScreen
			} else {
				m.screen = homeScreen
			}
			m.query.SetValue("")
			m.pickerSelected = 0
		case "up":
			if len(choices) > 0 {
				m.pickerSelected = (m.pickerSelected + len(choices) - 1) % len(choices)
			}
		case "down":
			if len(choices) > 0 {
				m.pickerSelected = (m.pickerSelected + 1) % len(choices)
			}
		case "enter":
			if len(choices) == 0 {
				break
			}
			choice := choices[min(m.pickerSelected, len(choices)-1)]
			if m.screen == reviewHeadScreen {
				m.review.head = choice
				m.screen = reviewBaseScreen
				m.query.SetValue("")
				m.pickerSelected = 0
				break
			}
			m.review.base = choice
			m.notice = ""
			m.screen = reviewConfirmScreen
		default:
			var cmd tea.Cmd
			m.query, cmd = m.query.Update(msg)
			m.pickerSelected = 0
			return cmd
		}
	case reviewConfirmScreen:
		switch key {
		case "esc":
			m.screen = reviewBaseScreen
		case "left", "up":
			m.review.mode = (m.review.mode + len(reviewModes) - 1) % len(reviewModes)
		case "right", "down":
			m.review.mode = (m.review.mode + 1) % len(reviewModes)
		case "enter":
			return m.startReview()
		}
	case reviewRunningScreen:
		if key == "t" {
			m.review.showReasoning = !m.review.showReasoning
			if m.review.showReasoning {
				m.viewer.SetContent(m.review.reasoning)
				m.viewer.GotoBottom()
			}
		} else if key == "esc" {
			m.cancelReview()
			m.notice = "Canceling review..."
		} else if m.review.showReasoning && m.review.reasoning != "" {
			var cmd tea.Cmd
			m.viewer, cmd = m.viewer.Update(msg)
			return cmd
		}
	case reviewReportScreen:
		switch key {
		case "esc":
			m.screen = homeScreen
			m.notice = ""
		case "home":
			m.viewer.GotoTop()
		case "end":
			m.viewer.GotoBottom()
		default:
			var cmd tea.Cmd
			m.viewer, cmd = m.viewer.Update(msg)
			return cmd
		}
	}
	return nil
}
func (m *model) startReview() tea.Cmd {
	ctx, cancel := context.WithCancel(m.ctx)
	m.review.cancel = cancel
	m.review.id++
	id := m.review.id
	r := m.review
	mode, cwd, providerPath := reviewModes[r.mode].value, m.cwd, m.path
	m.review.progress = &reviewProgressBuffer{}
	m.review.done = make(chan struct{})
	m.review.started = time.Now()
	m.review.stage = "Preparing Git snapshot"
	m.review.reasoning = ""
	m.review.showReasoning = false
	progress, done := m.review.progress, m.review.done
	m.screen = reviewRunningScreen
	m.notice = "Preparing Git snapshot..."
	worker := func() tea.Msg {
		defer close(done)
		result := reviewFinished{id: id}
		snapshot, err := review.Prepare(ctx, review.PrepareOptions{Repository: r.root, Head: r.head.SHA, Base: r.base.SHA})
		if err != nil {
			result.err = err
			return result
		}
		if mode != engine.ModeAI {
			progress.publish(engine.Progress{Stage: "Running static analysis"})
			result.static, result.err = engine.ResolveStaticStage(ctx, snapshot, cwd, mode, "", nil)
			if result.err != nil || !result.static.AIAllowed() {
				return result
			}
		}
		changed := false
		for _, f := range snapshot.Files {
			if f.Operation != "context" {
				changed = true
				break
			}
		}
		if !changed {
			result.empty = true
			return result
		}
		if err := ctx.Err(); err != nil {
			result.err = err
			return result
		}
		cfg, _, err := config.OpenForEdit(providerPath)
		if err != nil {
			result.err = fmt.Errorf("cannot load saved configuration: %w", err)
			return result
		}
		route, err := config.ResolveRouting(cfg, config.Overrides{})
		if err != nil {
			result.err = fmt.Errorf("configure a primary profile in Providers and routing: %w", err)
			return result
		}
		progress.publish(engine.Progress{Stage: "building plan"})
		plan, err := engine.BuildContext(ctx, engine.WrapSnapshot(snapshot, nil), route, "")
		if err != nil {
			result.err = err
			return result
		}
		plan.AttachStaticStage(result.static)
		dir, err := reviewTempDir(r.root)
		if err != nil {
			result.err = err
			return result
		}
		defer func() { _ = os.RemoveAll(dir) }()
		result.result, result.err = engine.RunObserved(ctx, plan, cfg, dir, progress.publish)
		return result
	}
	results := make(chan tea.Msg, 1)
	go func() { results <- worker() }()
	return tea.Batch(func() tea.Msg { return <-results }, reviewClock(id))
}

func reviewTempDir(root string) (string, error) {
	for _, base := range []string{os.TempDir(), "/tmp"} {
		resolved, err := filepath.EvalSymlinks(base)
		if err != nil {
			continue
		}
		relative, err := filepath.Rel(root, resolved)
		if err == nil && (relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator))) {
			return os.MkdirTemp(resolved, "marinadoreview-interactive-")
		}
	}
	return "", errors.New("cannot find a temporary directory outside the reviewed repository")
}

func (m *model) refreshReviewProgress() {
	event, reasoning, reset := m.review.progress.snapshot()
	if event.Stage != "" {
		if event.Model == "" {
			m.review.stage = event.Stage
		} else {
			m.review.stage = fmt.Sprintf("%s  %s %s  attempt %d  %d/%d", event.Stage, event.Role, event.Model, event.Attempt, event.Completed, event.Total)
		}
		if m.review.cancel != nil {
			m.notice = ""
		}
	}
	if reset || m.review.reasoning != reasoning {
		m.review.reasoning = reasoning
		if m.review.showReasoning {
			follow := reset || m.viewer.AtBottom()
			m.viewer.SetContent(reasoning)
			if follow {
				m.viewer.GotoBottom()
			}
		}
	}
}

func (m *model) receiveReviewFinished(msg reviewFinished) {
	if msg.id != m.review.id || m.screen != reviewRunningScreen {
		return
	}
	m.cancelReview()
	m.review.reasoning = ""
	m.review.showReasoning = false
	m.review.progress = nil
	m.screen = reviewReportScreen
	m.notice = ""
	var b strings.Builder
	fmt.Fprintf(&b, "%s → %s\n", safeText(m.review.base.Name), safeText(m.review.head.Name))
	if msg.static != nil {
		writeStaticReviewReport(&b, msg.static.Report)
		if msg.static.AIAllowed() && !msg.empty {
			b.WriteString("\nAI review\n")
		}
	}
	if msg.empty {
		b.WriteString("Empty diff.\n")
	} else if msg.result.Kind != "" {
		status := msg.result.Status
		if errors.Is(msg.err, context.Canceled) || errors.Is(msg.err, context.DeadlineExceeded) {
			status = "canceled"
		}
		fmt.Fprintf(&b, "Status: %s\nChecked blocks: %d\n", safeText(status), len(msg.result.Result.CheckedBlockIDs))
		if msg.result.Status != "complete" {
			b.WriteString("Coverage is incomplete.\n")
		}
		if len(msg.result.Result.Findings) == 0 {
			b.WriteString("No findings.\n")
		}
		for _, f := range msg.result.Result.Findings {
			line := ""
			if f.NewLine != nil {
				line = fmt.Sprintf(":%d", *f.NewLine)
			} else if f.OldLine != nil {
				line = fmt.Sprintf(":%d (old line)", *f.OldLine)
			}
			severity := map[int]string{1: "Warning", 2: "Error", 3: "Critical"}[f.Severity]
			fmt.Fprintf(&b, "\n%s: %s\n%s%s\n%s\n", severity, safeReviewText(f.Title), safeText(f.FilePath), line, safeReviewText(f.Message))
			if evidence := reviewEvidenceExcerpt(f.Evidence); evidence != "" {
				fmt.Fprintf(&b, "%s\n", evidence)
			}
		}
		for _, s := range msg.result.Result.Strengths {
			fmt.Fprintf(&b, "\nStrength: %s\n%s\n", safeReviewText(s.Title), safeReviewText(s.Message))
		}
		for _, s := range msg.result.Result.Limitations {
			fmt.Fprintf(&b, "\nLimitation: %s\n", safeReviewText(s))
		}
	} else if errors.Is(msg.err, context.Canceled) || errors.Is(msg.err, context.DeadlineExceeded) {
		b.WriteString("Status: canceled\nCoverage is incomplete.\n")
	}
	if msg.err != nil && !errors.Is(msg.err, engine.ErrIncompleteReview) && !errors.Is(msg.err, context.Canceled) && !errors.Is(msg.err, context.DeadlineExceeded) {
		fmt.Fprintf(&b, "\n%s\n", safeText(msg.err.Error()))
	}
	m.viewer.SetContent(b.String())
	m.viewer.GotoTop()
}
func reviewEvidenceExcerpt(value string) string {
	var entries []review.Evidence
	if json.Unmarshal([]byte(value), &entries) == nil && len(entries) > 0 {
		value = entries[0].Quote
	}
	text := []rune(safeReviewText(value))
	const limit = 240
	if len(text) > limit {
		return string(text[:limit]) + "…"
	}
	return string(text)
}

func (m *model) reviewView() (string, []string, int, string) {
	switch m.screen {
	case reviewHeadScreen, reviewBaseScreen:
		title := "Select head"
		if m.screen == reviewBaseScreen {
			title = "Select base"
		}
		body := []string{m.query.View(), ""}
		for i, b := range m.reviewChoices() {
			body = append(body, selection(safeText(b.Name)+"  "+b.SHA[:min(8, len(b.SHA))], i == m.pickerSelected))
		}
		return title, body, m.pickerSelected + 2, "Type to filter  ↑/↓ select  Enter apply  Esc back"
	case reviewConfirmScreen:
		mode := reviewModes[m.review.mode]
		confirm, foot := "Enter starts review and sends source to the saved provider.", "Enter sends source  ←/→ mode  Esc back"
		if mode.value == engine.ModeStatic {
			confirm, foot = "Enter starts review locally.", "Enter local only  ←/→ mode  Esc back"
		}
		return "Start review", []string{
			"Repository: " + safeText(filepath.Base(m.review.root)),
			"Head: " + m.review.head.SHA[:min(8, len(m.review.head.SHA))] + "  " + safeText(m.review.head.Name),
			"Base: " + m.review.base.SHA[:min(8, len(m.review.base.SHA))] + "  " + safeText(m.review.base.Name),
			"Mode: " + mode.label,
			"",
			confirm,
		}, -1, foot
	case reviewRunningScreen:
		if m.review.showReasoning && m.review.reasoning != "" {
			return "Model reasoning", strings.Split(m.viewer.View(), "\n"), -1, "t progress  ↑/↓ scroll  Esc cancel  Ctrl+C quit"
		}
		foot := "Esc cancel  Ctrl+C quit"
		if reviewModes[m.review.mode].value != engine.ModeStatic {
			foot = "t reasoning  " + foot
		}
		return "Review in progress", []string{safeText(m.review.stage), "Elapsed: " + time.Since(m.review.started).Round(time.Second).String()}, -1, foot
	default:
		return "Review report", strings.Split(m.viewer.View(), "\n"), -1, "↑/↓ PgUp/PgDn Home/End scroll  Esc back"
	}
}
