package tui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func reviewTestGit(t *testing.T, repo string, args ...string) {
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

func reviewPolicyFixture(t *testing.T) (root, cwd, localConfig string) {
	t.Helper()
	root = t.TempDir()
	reviewTestGit(t, root, "init", "--initial-branch=main", "-q")
	path := filepath.Join(root, "sample.go")
	base := "package example\nfunc value() string { return \"base\" }\n"
	if err := os.WriteFile(path, []byte(base), 0600); err != nil {
		t.Fatal(err)
	}
	reviewTestGit(t, root, "add", "sample.go")
	reviewTestGit(t, root, "commit", "-qm", "base")
	reviewTestGit(t, root, "checkout", "-qb", "work")
	head := strings.Replace(base, "\"base\"", "\""+strings.Repeat("x", 48)+"\"", 1)
	if err := os.WriteFile(path, []byte(head), 0600); err != nil {
		t.Fatal(err)
	}
	reviewTestGit(t, root, "add", "sample.go")
	reviewTestGit(t, root, "commit", "-qm", "head")
	cwd = filepath.Join(root, "nested")
	localConfig = filepath.Join(cwd, ".marinadoreview", "config.toml")
	if err := os.MkdirAll(filepath.Dir(localConfig), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(localConfig, []byte("max_line_length = 50\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return root, cwd, localConfig
}

func confirmReviewFixture(t *testing.T, m *model) {
	t.Helper()
	load := m.openReview()
	m.Update(load())
	m.Update(key(tea.KeyEnter, ""))
	m.Update(tea.PasteMsg{Content: "main"})
	m.Update(key(tea.KeyEnter, ""))
	if m.screen != reviewConfirmScreen || m.review.head.Name != "work" || m.review.base.Name != "main" {
		t.Fatalf("review did not reach pinned confirmation: %s", m.notice)
	}
}

func runConfirmedReviewFixture(t *testing.T, m *model) string {
	t.Helper()
	return startReviewFixture(t, m)()
}

func startReviewFixture(t *testing.T, m *model) func() string {
	t.Helper()
	_, cmd := m.Update(key(tea.KeyEnter, ""))
	if cmd == nil {
		t.Fatal("confirmation did not start the worker")
	}
	commands, ok := cmd().(tea.BatchMsg)
	if !ok || len(commands) == 0 {
		t.Fatal("confirmation did not return its worker command")
	}
	return func() string {
		t.Helper()
		finished, ok := commands[0]().(reviewFinished)
		if !ok {
			t.Fatal("worker did not return a review report")
		}
		m.Update(finished)
		if m.screen != reviewReportScreen {
			t.Fatal("worker result did not open report")
		}
		return m.viewer.GetContent()
	}
}

func writeReviewTestProvider(t *testing.T, url string) string {
	t.Helper()
	t.Setenv("MTR_TUI_STATIC_TEST_KEY", "synthetic-test-key")
	provider := filepath.Join(t.TempDir(), "config.json")
	config := `{"version":1,"routing":{"primary":"local"},"profiles":{"local":{"baseUrl":"` + url + `","model":"fake","apiKeyEnv":"MTR_TUI_STATIC_TEST_KEY","contextLength":65536}}}`
	if err := os.WriteFile(provider, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	return provider
}

func TestInteractiveStaticReviewWithoutProvider(t *testing.T) {
	root, cwd, _ := reviewPolicyFixture(t)
	if err := os.Mkdir(filepath.Join(root, ".marinadoreview"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".marinadoreview", "config.toml"), []byte("invalid = [\n"), 0600); err != nil {
		t.Fatal(err)
	}
	provider := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(provider, []byte("invalid JSON"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	m := newModel(t.Context(), provider)
	t.Chdir(t.TempDir())
	confirmReviewFixture(t, m)
	if view := m.View().Content; !strings.Contains(view, "Static + AI") || !strings.Contains(view, "sends source") {
		t.Fatalf("missing default mode or consent: %s", view)
	}
	m.Update(key(tea.KeyRight, ""))
	if view := m.View().Content; !strings.Contains(view, "Static only") || strings.Contains(view, "sends source") {
		t.Fatalf("missing offline mode or incorrect consent: %s", view)
	}
	text := runConfirmedReviewFixture(t, m)
	for _, expected := range []string{"Static analysis", "Checked files: 1", "sample.go", "MAX_LINE_LENGTH", "maximum 50"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("static report omits %q: %q", expected, text)
		}
	}
	if strings.Contains(text, "AI review") || strings.Contains(text, "Cannot load saved configuration") {
		t.Fatalf("offline review attempted to load an AI provider: %q", text)
	}
}

func TestInteractiveAllReviewFixesPolicyBeforeProvider(t *testing.T) {
	_, cwd, localConfig := reviewPolicyFixture(t)
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if err := os.WriteFile(localConfig, []byte("max_line_length = [\n"), 0600); err != nil {
			t.Error(err)
			http.Error(w, "cannot alter fixture", http.StatusInternalServerError)
			return
		}
		var envelope struct {
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&envelope); err != nil || len(envelope.Messages) < 2 {
			t.Errorf("cannot decode provider request: %v", err)
			http.Error(w, "invalid provider request", http.StatusBadRequest)
			return
		}
		var payload struct {
			Batch struct{ Blocks []struct{ ID string } }
		}
		if err := json.Unmarshal([]byte(envelope.Messages[1].Content), &payload); err != nil {
			t.Error(err)
			http.Error(w, "invalid provider payload", http.StatusBadRequest)
			return
		}
		if strings.Contains(envelope.Messages[1].Content, "MAX_LINE_LENGTH") {
			t.Error("local findings entered the provider payload")
		}
		ids := make([]string, 0, len(payload.Batch.Blocks))
		for _, block := range payload.Batch.Blocks {
			ids = append(ids, block.ID)
		}
		content, err := json.Marshal(map[string]any{"checkedBlockIds": ids, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": []any{}})
		if err == nil {
			err = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(content)}, "finish_reason": "stop"}}})
		}
		if err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	provider := writeReviewTestProvider(t, server.URL)
	t.Chdir(cwd)
	m := newModel(t.Context(), provider)
	confirmReviewFixture(t, m)
	if calls.Load() != 0 {
		t.Fatal("review submitted source before confirmation")
	}
	text := runConfirmedReviewFixture(t, m)
	if calls.Load() != 1 || !strings.Contains(text, "MAX_LINE_LENGTH") || !strings.Contains(text, "maximum 50") || !strings.Contains(text, "AI review") || !strings.Contains(text, "Checked blocks: 1") {
		t.Fatalf("combined report did not retain pre-provider analysis: %q (requests=%d)", text, calls.Load())
	}

	confirmReviewFixture(t, m)
	text = runConfirmedReviewFixture(t, m)
	if calls.Load() != 1 || !strings.Contains(text, "config.toml") || strings.Contains(text, "Checked blocks:") {
		t.Fatalf("new review did not reject the updated policy before contacting the provider: %q (requests=%d)", text, calls.Load())
	}

	confirmReviewFixture(t, m)
	m.Update(key(tea.KeyLeft, ""))
	text = runConfirmedReviewFixture(t, m)
	if calls.Load() != 2 || !strings.Contains(text, "Checked blocks: 1") || strings.Contains(text, "Static analysis") {
		t.Fatalf("explicit AI mode did not retain its behavior with a malformed static policy: %q (requests=%d)", text, calls.Load())
	}
}

func TestInteractiveAllReviewKeepsStaticOnRoutingFailure(t *testing.T) {
	_, cwd, _ := reviewPolicyFixture(t)
	t.Chdir(cwd)
	m := newModel(t.Context(), filepath.Join(t.TempDir(), "missing.json"))
	confirmReviewFixture(t, m)
	text := runConfirmedReviewFixture(t, m)
	for _, expected := range []string{"Static analysis", "MAX_LINE_LENGTH", "AI review", "configure a primary profile"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("routing failure report omits %q: %q", expected, text)
		}
	}
}

func TestInteractiveAllReviewKeepsStaticOnCancellation(t *testing.T) {
	_, cwd, _ := reviewPolicyFixture(t)
	t.Chdir(cwd)
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m := newModel(ctx, writeReviewTestProvider(t, server.URL))
	confirmReviewFixture(t, m)
	finish := startReviewFixture(t, m)
	select {
	case <-entered:
		m.Update(key(tea.KeyEsc, ""))
	case <-ctx.Done():
		t.Fatal("review did not reach the provider")
	}
	text := finish()
	for _, expected := range []string{"Static analysis", "MAX_LINE_LENGTH", "AI review", "Status: canceled"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("canceled report omits %q: %q", expected, text)
		}
	}
}

func TestStaticReportIncludesFileMetricsAndCoverage(t *testing.T) {
	base, head, delta := 62, 72, 10
	var out strings.Builder
	writeStaticReviewReport(&out, staticanalysis.Result{
		Status: staticanalysis.Partial, CheckedFiles: 1,
		Findings: []staticanalysis.Finding{{
			Path: "sample.go", DeclaringType: "Service", Symbol: "Handle", Message: "Source metric",
			Range: staticanalysis.Range{StartLine: 5, StartColumn: 1}, Severity: staticanalysis.Warning,
			RuleID: staticanalysis.MaxFunctionLines, Base: &base, Head: &head, Delta: &delta,
			Threshold:   &staticanalysis.Threshold{Kind: staticanalysis.UpperBound, Value: 60},
			Publication: &staticanalysis.Publication{SuppressionReason: "low_actionability"},
		}, {
			Path: "sample.go", DeclaringType: "Service", Symbol: "Handle", RuleID: staticanalysis.IdenticalBranches,
			Range: staticanalysis.Range{StartLine: 12, StartColumn: 3}, SymbolRange: &staticanalysis.Range{StartLine: 5, StartColumn: 1},
			Related:     []staticanalysis.RelatedLocation{{Path: "sample.go", Range: staticanalysis.Range{StartLine: 8, StartColumn: 2}}},
			Message:     "Объедините условия.",
			Publication: &staticanalysis.Publication{InlineEligible: true},
		}},
		Coverage: []staticanalysis.FileCoverage{{Path: "other.go", Status: "limited", Reason: "source_unavailable"}},
	})
	for _, expected := range []string{"Static analysis", "partial", "sample.go", "Service.Handle", "5:1", "MAX_FUNCTION_LINES", "Base 62 → Head 72 (+10)  maximum 60", "Related sample.go:8:2", "other.go — source unavailable", "Diagnostic: low_actionability", "Recommendation: Объедините условия."} {
		if !strings.Contains(out.String(), expected) {
			t.Fatalf("static report omits %q: %q", expected, out.String())
		}
	}
	if strings.Count(out.String(), "Service.Handle") != 1 {
		t.Fatal("findings from the same method appeared in separate groups")
	}
	if strings.Contains(out.String(), "Source metric") {
		t.Fatal("suppressed text appeared as guidance")
	}
}

func TestStaticTerminalReportEscapesSourceText(t *testing.T) {
	var out strings.Builder
	const color = "\x1b[31m"
	const bidi = "\u202e"
	writeStaticReviewReport(&out, staticanalysis.Result{
		Status: staticanalysis.Partial,
		Findings: []staticanalysis.Finding{{
			Path: color + "fixture" + bidi + ".go", DeclaringType: "Service" + bidi,
			Symbol: "Review", Severity: staticanalysis.Warning, RuleID: staticanalysis.DuplicateMethods,
			Message: color + "The method repeats an earlier body." + bidi,
			Related: []staticanalysis.RelatedLocation{{Path: color + "part.go", Range: staticanalysis.Range{StartLine: 2, StartColumn: 1}}},
		}},
		Coverage: []staticanalysis.FileCoverage{{Path: color + "coverage.go", Reason: "limited" + bidi}},
	})
	rendered := out.String()
	if strings.ContainsRune(rendered, '\x1b') || strings.Contains(rendered, bidi) {
		t.Fatal("static report emitted terminal-control text")
	}
	for _, expected := range []string{"fixture.go", "Service.Review", "The method repeats an earlier body.", "part.go:2:1", "coverage.go"} {
		if !strings.Contains(rendered, expected) {
			t.Errorf("terminal report is missing %q", expected)
		}
	}
}
