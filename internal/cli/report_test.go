package cli

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestHTMLCommentIndex(t *testing.T) {
	line := 5
	snapshot := review.Snapshot{Files: []review.FileSnapshot{
		{NewPath: "main.go", Operation: "A", Hunks: []review.Hunk{{NewStart: line, NewCount: 1, Lines: []string{"+var count int"}}}},
	}}
	comments := review.BatchResult{
		Findings: []review.Finding{
			{FilePath: "main.go", NewLine: &line, Severity: 1, Title: "Incorrect total"},
			{FilePath: "main.go", NewLine: &line, Severity: 2, Title: "Race on count"},
		},
		Strengths:  []review.Strength{{FilePath: "other.go", OldLine: &line, Title: "Clear names"}},
		Candidates: []review.CandidateDecision{{State: "Rejected", Output: json.RawMessage(`{"title":"x","message":"x"}`)}},
	}
	render := func(result review.BatchResult) string {
		t.Helper()
		var html strings.Builder
		if err := htmlReportTemplate.Execute(&html, newHTMLReview(snapshot, engine.Result{Status: "complete", Result: result}, engine.RunDetails{})); err != nil {
			t.Fatal(err)
		}
		return html.String()
	}
	page := render(comments)
	index, _, _ := strings.Cut(page, `class="file"`)
	for _, want := range []string{"Комментарии (3)", "Замечания (2)", "Сильные стороны (1)", "Warning", "Error", "main.go", "Head line 5", "other.go", "Base line 5"} {
		if !strings.Contains(index, want) {
			t.Errorf("comment index missing %q", want)
		}
	}
	for _, tt := range []struct{ id, title string }{
		{"finding-1", "Incorrect total"},
		{"finding-2", "Race on count"},
		{"strength-1", "Clear names"},
	} {
		link := regexp.MustCompile(`(?s)<a href="#` + tt.id + `"[^>]*>(.*?)</a>`).FindStringSubmatch(index)
		card := regexp.MustCompile(`(?s)<article id="`+tt.id+`"[^>]*>(.*?)</article>`).FindAllStringSubmatch(page, -1)
		if link == nil || !strings.Contains(link[1], tt.title) || len(card) != 1 || !strings.Contains(card[0][1], tt.title) {
			t.Errorf("missing or incorrect link and card for %s", tt.title)
		}
	}
	if strings.Contains(page, "<h3>x</h3>") || strings.Count(page, "<article ") != 3 {
		t.Error("expected only the three accepted cards")
	}
	empty := render(review.BatchResult{})
	for _, want := range []string{"Комментарии (0)", "Замечаний нет", `href="#report-top"`, `id="report-top"`, "Наверх"} {
		if !strings.Contains(empty, want) {
			t.Errorf("empty report missing %q", want)
		}
	}
	if strings.Contains(empty, "<article ") {
		t.Error("empty report rendered a comment card")
	}
}

func TestReviewWithUI(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	repo := filepath.Join(dir, "source")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %s (%v)", args, data, err)
		}
		return strings.TrimSpace(string(data))
	}
	write := func(path, content string, mode fs.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	git("init", repo)
	commit := func(message string) string {
		t.Helper()
		git("-C", repo, "add", ".")
		git("-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "-m", message)
		return git("-C", repo, "rev-parse", "HEAD")
	}
	const after = `func main() { println("<script>pinned</script>") }`
	const testToken = "synthetic-report-secret"
	const policy = "Review <constraints>.\nInternal reference " + testToken
	write(filepath.Join(repo, "main.go"), "package main\nfunc main() {}\n", 0600)
	base := commit("base")
	write(filepath.Join(repo, "main.go"), "package main\n"+after+"\n", 0600)
	head := commit("head")
	write(filepath.Join(repo, "main.go"), "WORKTREE_ONLY", 0600)
	staticConfig := filepath.Join(dir, ".marinadoreview", "config.toml")
	if err := os.Mkdir(filepath.Dir(staticConfig), 0700); err != nil {
		t.Fatal(err)
	}
	const staticPolicy = "max_line_length = 40\n"
	write(staticConfig, staticPolicy, 0600)

	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if call == 2 {
			if err := os.WriteFile(staticConfig, []byte("max_line_length = [\n"), 0600); err != nil {
				t.Error(err)
			}
		}
		time.Sleep(12 * time.Millisecond)
		if call == 2 || call == 3 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		var request struct {
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) < 2 {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var input struct {
			Batch struct{ Blocks []struct{ ID string } }
		}
		if err := json.Unmarshal([]byte(request.Messages[1].Content), &input); err != nil || len(input.Batch.Blocks) != 1 {
			t.Errorf("decode review batch: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		id := input.Batch.Blocks[0].ID
		finding := map[string]any{
			"blockId": id, "ruleId": "BEHAVIOR", "invariantId": "output", "severity": "Error",
			"title": "Unexpected output", "message": "Inspect the <output>.", "confidence": 0.9,
			"evidence":          []any{map[string]any{"blockId": id, "revision": "head", "startLine": 2, "endLine": 2, "quote": after}},
			"requiredSymbolIds": []string{}, "graphEdgeIds": []string{},
		}
		model, err := json.Marshal(map[string]any{"checkedBlockIds": []string{id}, "findings": []any{finding}, "strengths": []any{}, "unconfirmedDependencies": []any{}})
		if err != nil {
			t.Error(err)
			return
		}
		response := map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(model)}, "finish_reason": "stop"}}}
		if call <= 5 {
			response["usage"] = map[string]int{"prompt_tokens": 120, "completion_tokens": 35}
		}
		if err := json.NewEncoder(w).Encode(response); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	config := filepath.Join(dir, "config.json")
	write(config, `{"version":1,"routing":{"primary":"local","fallback":"backup"},"profiles":{
		"local":{"baseUrl":"`+server.URL+`","model":"fake","apiKeyEnv":"MTR_REPORT_TOKEN","contextLength":65536,"maximumAttempts":2},
		"backup":{"baseUrl":"`+server.URL+`","model":"fake-backup","apiKeyEnv":"MTR_REPORT_TOKEN","contextLength":65536}
	}}`, 0600)
	t.Setenv("MTR_REPORT_TOKEN", testToken)
	marker := filepath.Join(dir, "opened")
	t.Setenv("MTR_REPORT_OPENED", marker)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, name := range []string{"open", "xdg-open"} {
		write(filepath.Join(dir, name), "#!/bin/sh\nprintf '%s' \"$1\" > \"$MTR_REPORT_OPENED\"\n", 0700)
	}
	args := []string{"review", "--repo", repo, "--base-sha", base, "--start-sha", base, "--head-sha", head, "--config", config, "--system-prompt", policy}
	invoke := func(wantCode int, flags ...string) ([]byte, string) {
		t.Helper()
		var out, errs bytes.Buffer
		if code := RunContext(t.Context(), append(args, flags...), &bytes.Buffer{}, &out, &errs); code != wantCode {
			t.Fatalf("exit %d, want %d: %s\n%s", code, wantCode, errs.String(), out.String())
		}
		return out.Bytes(), errs.String()
	}

	invoke(0, "--run-dir", "without-ui")
	for _, path := range []string{"tmp", marker} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("without --with-ui, %s should not exist: %v", path, err)
		}
	}

	assertReport := func(diagnostic string, hasUsage bool) string {
		t.Helper()
		opened, err := os.ReadFile(marker)
		if err != nil {
			t.Fatal(err)
		}
		path := string(opened)
		if !filepath.IsAbs(path) || !strings.Contains(diagnostic, path) {
			t.Fatalf("missing absolute report path in diagnostic: %q (%s)", path, diagnostic)
		}
		resolved, err := filepath.EvalSymlinks(filepath.Dir(path))
		wantDir, wantErr := filepath.EvalSymlinks(filepath.Join(dir, "tmp"))
		if err != nil || wantErr != nil || resolved != wantDir || !regexp.MustCompile(`^\d+_\d+_marinadoreview_report\.html$`).MatchString(filepath.Base(path)) {
			t.Fatalf("unexpected report path: %s", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		page := string(data)
		for _, want := range []string{`href="#file-1"`, `id="file-1"`, `class="diff-line removed"`, `class="diff-line added"`, "func main() {}", "&lt;script&gt;pinned&lt;/script&gt;", "Unexpected output", "Inspect the &lt;output&gt;.", "Head line 2"} {
			if !strings.Contains(page, want) {
				t.Errorf("report missing %q", want)
			}
		}
		_, footer, _ := strings.Cut(page, "<footer")
		footer, _, _ = strings.Cut(footer, "</footer>")
		for _, want := range []string{"Marina Do Review", "Ссылки", `href="https://github.com/maximgorbatyuk/marina-the-reviewer"`, "О нас", `href="https://github.com/maximgorbatyuk"`} {
			if !strings.Contains(footer, want) {
				t.Errorf("footer missing %q", want)
			}
		}
		if links := strings.Count(footer, "<a "); links != 2 {
			t.Errorf("footer has %d links, want 2", links)
		}
		const detailsTag = `<details class="review-notes review-details">`
		start := strings.Index(page, detailsTag)
		if start < 0 || start < strings.LastIndex(page, `class="file"`) || start > strings.Index(page, "<footer") {
			t.Error("expected a collapsed review details section after the diff and before the footer")
		} else {
			details, _, _ := strings.Cut(page[start:], "</details>")
			want := []string{"Review details", "System prompt", "Review &lt;constraints&gt;.\nInternal reference [REDACTED]", "Output contract", "<strong>fake</strong>", "Checked blocks", "Review ID"}
			if hasUsage {
				want = append(want, "<td>120</td>", "<td>35</td>", "<td>155</td>")
			} else {
				want = append(want, "No token counts were reported.")
			}
			for _, text := range want {
				if !strings.Contains(details, text) {
					t.Errorf("review details missing %q", text)
				}
			}
		}
		if strings.Contains(page, testToken) {
			t.Error("report exposed the configured API credential")
		}
		if strings.Contains(page, "<script>") || strings.Contains(page, "WORKTREE_ONLY") {
			t.Error("report rendered code as markup or included the working tree")
		}
		if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
			t.Errorf("report must be private: %v, %v", info, err)
		}
		return path
	}
	readReviewDuration := func(page []byte) time.Duration {
		t.Helper()
		field := regexp.MustCompile(`<dt>Review duration</dt><dd>([^<]+)</dd>`).FindSubmatch(page)
		if field == nil {
			t.Fatal("report is missing the review duration")
		}
		duration, err := time.ParseDuration(string(field[1]))
		if err != nil || duration <= 0 {
			t.Fatalf("invalid review duration: %s (%v)", field[1], err)
		}
		return duration
	}

	output, diagnostic := invoke(10, "--with-ui", "--run-dir", "with-ui", "--fail-on", "error")
	assertNativeSchema(t, output)
	result := readStaticCombinedTest(t, output)
	if result.Status != "complete" || result.AI == nil || len(result.AIFindings) != 1 {
		t.Fatalf("unexpected review status or findings: %s", result.Status)
	}
	if findings := result.StaticFindings; len(findings) != 1 || testValue(findings[0].RuleID) != "MAX_LINE_LENGTH" || findings[0].Measurement.Threshold == nil || testValue(findings[0].Measurement.Threshold.Value) != 40 {
		t.Fatalf("fallback changed the static report: %+v", findings)
	}
	write(staticConfig, staticPolicy, 0600)
	first := assertReport(diagnostic, true)
	data, err := os.ReadFile(first)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"AI requests (3)", "<strong>fake-backup</strong>", "backup · fallback", "attempt 2", "Token totals are partial."} {
		if !bytes.Contains(data, []byte(want)) {
			t.Errorf("report missing fallback execution details %q", want)
		}
	}
	durations := regexp.MustCompile(`<td class="request-duration">([^<]+)</td>`).FindAllSubmatch(data, -1)
	if len(durations) != 3 || len(durations) != len(result.AI.Attempts) {
		t.Fatalf("expected one duration for each request, got %d durations for %d requests", len(durations), len(result.AI.Attempts))
	}
	var requestTime time.Duration
	for i, attempt := range result.AI.Attempts {
		want := time.Duration(attempt.ElapsedMilliseconds) * time.Millisecond
		if got := string(durations[i][1]); got != want.String() || want < 10*time.Millisecond {
			t.Errorf("request %d duration = %q, want %s", i+1, got, want)
		}
		requestTime += want
	}
	if total := readReviewDuration(data); total < requestTime+200*time.Millisecond {
		t.Errorf("review duration %s excludes the wait between attempts (%s spent in requests)", total, requestTime)
	}

	firstBundle, _ := invoke(0, "--artifacts-dir", "bundle")
	readStaticCombinedTest(t, firstBundle)
	bundleDir := filepath.Join(dir, "bundle")
	timing := readBundleManifestTest(t, bundleDir)
	if timing.FinishedAt == nil || !timing.FinishedAt.After(timing.StartedAt) {
		t.Fatal("bundle did not retain its completion time")
	}
	output, diagnostic = invoke(0, "--artifacts-dir", "bundle", "--with-ui")
	replayed := readStaticCombinedTest(t, output)
	if replayed.Status != "complete" || calls.Load() != 5 {
		t.Fatalf("bundle replay changed its output or repeated inference: %s, %d requests", replayed.Status, calls.Load())
	}
	bundle, err := engine.OpenBundle(bundleDir, "")
	if err != nil {
		t.Fatal(err)
	}
	legacyResult, err := bundle.Content.Bytes(bundle.Manifest.Entries["result"])
	if err != nil {
		t.Fatal(err)
	}
	var legacyExport, nativeExport bytes.Buffer
	for _, tc := range []struct {
		input  []byte
		output *bytes.Buffer
	}{{legacyResult, &legacyExport}, {output, &nativeExport}} {
		var diagnostics bytes.Buffer
		if code := Run([]string{"compat", "export", "--input", "-"},
			bytes.NewReader(tc.input), tc.output, &diagnostics); code != 0 {
			t.Fatalf("compat export exit %d: %s", code, diagnostics.String())
		}
	}
	if nativeExport.Len() == 0 || !bytes.Equal(nativeExport.Bytes(), legacyExport.Bytes()) {
		t.Fatal("compat export changed the validated aggregate or findings")
	}
	second := assertReport(diagnostic, true)
	if second == first {
		t.Fatal("the second report overwrote the first")
	}
	data, err = os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := readReviewDuration(data), timing.FinishedAt.Sub(timing.StartedAt).Round(time.Millisecond); got != want {
		t.Errorf("replayed review duration is %s, want original duration %s", got, want)
	}
	var legacy map[string]json.RawMessage
	if err := json.Unmarshal(readPublicationFile(t, filepath.Join(bundleDir, "bundle.json")), &legacy); err != nil {
		t.Fatal(err)
	}
	delete(legacy, "finishedAt")
	manifest, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(dir, "bundle", "bundle.json"), string(manifest), 0600)
	_, diagnostic = invoke(0, "--artifacts-dir", "bundle", "--with-ui")
	data, err = os.ReadFile(assertReport(diagnostic, true))
	if err != nil || calls.Load() != 5 || !bytes.Contains(data, []byte("<dt>Review duration</dt><dd>Unavailable</dd>")) || !bytes.Contains(data, []byte(`class="request-duration"`)) {
		t.Fatalf("legacy bundle should only report its recorded request durations: %v", err)
	}

	for _, name := range []string{"open", "xdg-open"} {
		write(filepath.Join(dir, name), "#!/bin/sh\nprintf '%s' \"$1\" > \"$MTR_REPORT_OPENED\"\nexit 1\n", 0700)
	}
	write(filepath.Join(repo, "main.go"), "package main\n"+after+"\n", 0600)
	write(filepath.Join(repo, "binary.dat"), "\x00binary", 0600)
	partialHead := commit("add binary file")
	output, diagnostic = invoke(3, "--with-ui", "--run-dir", "partial", "--head-sha", partialHead)
	if err := json.Unmarshal(output, &result); err != nil || result.Status != "partial" || !strings.Contains(diagnostic, "could not open the HTML report") {
		t.Fatalf("browser failure changed the partial review: %s (%v)\n%s", output, err, diagnostic)
	}
	partialReport := assertReport(diagnostic, false)
	data, err = os.ReadFile(partialReport)
	if err != nil || !bytes.Contains(data, []byte("binary or non-UTF-8 source")) || !bytes.Contains(data, []byte("Review limitations")) {
		t.Fatalf("partial report missing coverage details: %v", err)
	}
}
