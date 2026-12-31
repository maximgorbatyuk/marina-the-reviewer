package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/reviewoutput"
)

func staticLocalProvider(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request struct {
			Messages []struct{ Content string }
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) < 2 {
			t.Errorf("bad provider request: %v", err)
			http.Error(w, "invalid request", 400)
			return
		}
		prompt := request.Messages[1].Content
		var input struct {
			Batch struct{ Blocks []struct{ ID string } }
		}
		if err := json.Unmarshal([]byte(prompt), &input); err != nil || len(input.Batch.Blocks) == 0 ||
			strings.Contains(prompt, "MAX_LINE_LENGTH") || strings.Contains(prompt, "StaticReviewResult") {
			t.Errorf("bad AI input or static data in request: %v", err)
			http.Error(w, "invalid input", 400)
			return
		}
		ids := make([]string, 0, len(input.Batch.Blocks))
		for _, b := range input.Batch.Blocks {
			ids = append(ids, b.ID)
		}
		model, err := json.Marshal(map[string]any{"checkedBlockIds": ids, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": []any{}})
		if err == nil {
			err = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": string(model)}, "finish_reason": "stop"}}})
		}
		if err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("MTR_STATIC_LOCAL_KEY", "fake-key")
	config := filepath.Join(t.TempDir(), "provider.json")
	data := `{"version":1,"routing":{"primary":"local"},"profiles":{"local":{"baseUrl":"` + server.URL + `","model":"fixture","apiKeyEnv":"MTR_STATIC_LOCAL_KEY","contextLength":65536}}}`
	if err := os.WriteFile(config, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return config, &calls
}

func TestStaticAutomaticReviewRetainsStaticOnFailure(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"failure.go": "package demo\n// " + strings.Repeat("x", 130) + "\nfunc f() {}\n"})
	pins := []string{"review", "--repo", repo, "--base", "HEAD^", "--no-fallback"}
	code, out, _ := invokeStaticWorkflow(t, append(append([]string{}, pins...), "--config", filepath.Join(cwd, "missing.json"))...)
	configFailure := readStaticCombinedTest(t, out)
	if code != 2 || testValue(configFailure.AIReason) != "provider_configuration_failed" || len(configFailure.StaticFindings) != 1 || configFailure.AI != nil {
		t.Fatalf("configuration failure: exit %d, result %+v", code, configFailure)
	}
	for _, tc := range []struct {
		name string
		code int
	}{{"provider failure", 4}, {"cancellation", 130}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				if tc.code == 130 {
					cancel()
				}
				http.Error(w, "synthetic transport error", http.StatusBadGateway)
			}))
			defer server.Close()
			args := append(append([]string{}, pins...), "--base-url", server.URL, "--model", "fixture", "--api-key", "synthetic-token")
			var out, stderr bytes.Buffer
			code := RunContext(ctx, args, strings.NewReader(""), &out, &stderr)
			result := readStaticCombinedTest(t, out.Bytes())
			if code != tc.code || calls.Load() == 0 || len(result.StaticFindings) != 1 {
				t.Fatalf("exit %d, requests %d, static %+v, stderr %q", code, calls.Load(), result.Static, stderr.String())
			}
			if tc.code == 130 && (testValue(result.AIReason) != "canceled" || result.Status != "canceled") {
				t.Fatalf("unexpected cancellation status: %+v", result)
			}
		})
	}
}

func invokeStaticWorkflow(t *testing.T, args ...string) (int, []byte, string) {
	t.Helper()
	var out, stderr bytes.Buffer
	code := RunContext(t.Context(), args, strings.NewReader(""), &out, &stderr)
	return code, out.Bytes(), stderr.String()
}

func readStaticCombinedTest(t *testing.T, out []byte) reviewoutput.Result {
	t.Helper()
	result := decodeNativeTest(t, out)
	if result.Mode != "all" || result.Static == nil {
		t.Fatalf("expected all-mode result with static metadata: %q", result.Mode)
	}
	return result
}

func TestStaticAutomaticReview(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"reviewed.go": "package demo\n\n// " + strings.Repeat("x", 30) + "\nfunc reviewed() int { return 1 }\n"})
	pins := []string{"review", "--repo", repo, "--base", "HEAD^"}
	config, calls := staticLocalProvider(t)
	args := append(append([]string{}, pins...), "--config", config, "--no-fallback")
	code, out, stderr := invokeStaticWorkflow(t, args...)
	if code != 0 || calls.Load() != 1 {
		t.Fatalf("default review: exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
	}
	first := readStaticCombinedTest(t, out)
	if first.Status != "complete" || first.Static.CheckedFiles != 1 || len(first.StaticFindings) != 0 || first.AI == nil {
		t.Fatalf("unexpected default result: %+v", first.Static)
	}
	toml := writeStaticTestConfig(t, cwd, "max_line_length = 22\nseverity.max_line_length = 'warning'\n")
	stopDir := filepath.Join(cwd, "stopped-run")
	code, out, stderr = invokeStaticWorkflow(t, append(append([]string{}, pins...), "--stop-before-ai-on", "warning", "--config", filepath.Join(cwd, "missing.json"), "--run-dir", stopDir)...)
	if code != 10 || calls.Load() != 1 {
		t.Fatalf("stop before AI: exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
	}
	stopped := readStaticCombinedTest(t, out)
	if testValue(stopped.AIReason) != "stopped_before_ai" || stopped.AI != nil || len(stopped.StaticFindings) == 0 {
		t.Fatalf("unexpected stopped result: %+v", stopped)
	}
	for _, finding := range stopped.StaticFindings {
		if finding.Review == nil || finding.Review.InlineEligible == nil || *finding.Review.InlineEligible {
			t.Fatalf("line metric stopped AI without recording its suppressed publication: %+v", finding)
		}
	}
	if _, err := os.Stat(stopDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stopped review created AI state: %v", err)
	}
	code, out, stderr = invokeStaticWorkflow(t, append(append([]string{}, args...), "--fail-on", "warning")...)
	if code != 10 || calls.Load() != 2 || readStaticCombinedTest(t, out).AI == nil {
		t.Fatalf("fail-on after execution: exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
	}
	if err := os.WriteFile(toml, []byte("invalid_settings_marker = [\n"), 0600); err != nil {
		t.Fatal(err)
	}
	code, out, stderr = invokeStaticWorkflow(t, args...)
	if code != 2 || calls.Load() != 2 || len(out) != 0 || !strings.Contains(stderr, "config.toml") || strings.Contains(stderr, "invalid_settings_marker") {
		t.Fatalf("invalid static policy: exit %d, requests %d, stdout %q, stderr %q", code, calls.Load(), out, stderr)
	}
	code, out, stderr = invokeStaticWorkflow(t, append(append([]string{}, args...), "--mode", "ai")...)
	var old struct{ Kind string }
	if err := json.Unmarshal(out, &old); err != nil || old.Kind != "ReviewResult" || code != 0 || calls.Load() != 3 {
		t.Fatalf("legacy AI path: exit %d, requests %d, kind %q, stderr %q", code, calls.Load(), old.Kind, stderr)
	}
}

func TestStaticPlanResume(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"example.go": "package example\n// " + strings.Repeat("x", 55) + "\nfunc f() {}\n"})
	config, calls := staticLocalProvider(t)
	writeStaticTestConfig(t, cwd, "max_line_length = 35\n")
	code, out, stderr := invokeStaticWorkflow(t, "review", "--mode", "static", "--repo", repo, "--base", "HEAD^")
	if code != 0 {
		t.Fatalf("static review exit %d, stderr %q", code, stderr)
	}
	direct := decodeStaticTestResult(t, out)
	snapshotPath, planPath, runDir := filepath.Join(cwd, "snapshot.json"), filepath.Join(cwd, "plan.json"), filepath.Join(cwd, "run")
	code, _, stderr = invokeStaticWorkflow(t, "prepare", "--repo", repo, "--base", "HEAD^", "--output", snapshotPath)
	if code != 0 {
		t.Fatalf("prepare exit %d, stderr %q", code, stderr)
	}
	code, _, stderr = invokeStaticWorkflow(t, "plan", "--mode", "all", "--input", snapshotPath, "--config", config, "--output", planPath)
	if code != 0 || calls.Load() != 0 {
		t.Fatalf("plan: exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
	}
	planData, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	var saved engine.Plan
	if err := json.Unmarshal(planData, &saved); err != nil || saved.Kind != "ReviewPlan" || saved.Static == nil ||
		saved.Static.Mode != "all" || saved.Static.Digest == "" || len(saved.Static.Report.Findings) != 1 ||
		saved.Static.Report.Findings[0].Publication == nil || saved.Static.Report.Findings[0].Publication.InlineEligible {
		t.Fatalf("plan did not retain the executed static stage: %v, %+v", err, saved)
	}
	changed := t.TempDir()
	writeStaticTestConfig(t, changed, "unknown_setting = [\n")
	t.Chdir(changed)
	run := []string{"run", "--input", planPath, "--config", config, "--run-dir", runDir}
	for range 2 {
		code, out, stderr := invokeStaticWorkflow(t, run...)
		if code != 0 || calls.Load() != 1 {
			t.Fatalf("saved run: exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
		}
		res := readStaticCombinedTest(t, out)
		if !reflect.DeepEqual(res.StaticFindings, direct.StaticFindings) || res.AI == nil {
			t.Fatalf("saved review lost its results: %+v", res.Static)
		}
	}
	tampered := bytes.Replace(planData, []byte(saved.Static.Digest), []byte(strings.Repeat("0", len(saved.Static.Digest))), 1)
	if err := os.WriteFile(planPath, tampered, 0600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr = invokeStaticWorkflow(t, run...)
	if code != 5 || calls.Load() != 1 || !strings.Contains(stderr, "static") {
		t.Fatalf("tampered static plan: exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
	}
}

func TestRunRejectsMissingStaticStageBeforeAI(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"example.go": "package example\n\nfunc f() {}\n"})
	config, calls := staticLocalProvider(t)
	snapshotPath := filepath.Join(cwd, "snapshot.json")
	code, _, stderr := invokeStaticWorkflow(t, "prepare", "--repo", repo, "--base", "HEAD^", "--output", snapshotPath)
	if code != 0 {
		t.Fatalf("prepare exit %d, stderr %q", code, stderr)
	}
	makePlan := func(mode string) []byte {
		t.Helper()
		code, data, stderr := invokeStaticWorkflow(t, "plan", "--mode", mode, "--input", snapshotPath, "--config", config)
		if code != 0 || calls.Load() != 0 {
			t.Fatalf("plan %s: exit %d, requests %d, stderr %q", mode, code, calls.Load(), stderr)
		}
		return data
	}
	combined, legacy := makePlan("all"), makePlan("ai")
	for _, tc := range []struct {
		name   string
		edit   func(map[string]json.RawMessage)
		config string
	}{
		{"omitted stage", func(plan map[string]json.RawMessage) { delete(plan, "static") }, config},
		{"null stage", func(plan map[string]json.RawMessage) { plan["static"] = json.RawMessage("null") }, config},
		{"configuration unavailable", func(plan map[string]json.RawMessage) { delete(plan, "static") }, filepath.Join(cwd, "missing.json")},
		{"stage in an AI plan", func(plan map[string]json.RawMessage) { plan["schemaVersion"] = json.RawMessage("1") }, config},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var plan map[string]json.RawMessage
			if err := json.Unmarshal(combined, &plan); err != nil || len(plan["static"]) == 0 {
				t.Fatalf("plan had no static stage: %v", err)
			}
			tc.edit(plan)
			data, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}
			planPath := filepath.Join(t.TempDir(), "plan.json")
			if err = os.WriteFile(planPath, data, 0600); err != nil {
				t.Fatal(err)
			}
			runDir := filepath.Join(t.TempDir(), "run")
			before := calls.Load()
			code, _, stderr := invokeStaticWorkflow(t, "run", "--input", planPath, "--config", tc.config, "--run-dir", runDir)
			if code != 5 || calls.Load() != before || !strings.Contains(stderr, "static") {
				t.Fatalf("invalid static plan: exit %d, requests %d, stderr %q", code, calls.Load()-before, stderr)
			}
			if _, err = os.Stat(runDir); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("invalid plan created execution state: %v", err)
			}
		})
	}
	var old struct {
		SchemaVersion int
		Static        json.RawMessage
	}
	if err := json.Unmarshal(legacy, &old); err != nil || old.SchemaVersion != 1 || len(old.Static) != 0 {
		t.Fatalf("legacy plan wire format changed: %v", err)
	}
	legacyPath := filepath.Join(cwd, "old-plan.json")
	if err := os.WriteFile(legacyPath, legacy, 0600); err != nil {
		t.Fatal(err)
	}
	before := calls.Load()
	code, out, stderr := invokeStaticWorkflow(t, "run", "--input", legacyPath, "--config", config, "--run-dir", filepath.Join(cwd, "legacy-run"))
	var result struct{ Kind string }
	if err := json.Unmarshal(out, &result); err != nil || result.Kind != "ReviewResult" || code != 0 || calls.Load() != before+1 {
		t.Fatalf("legacy plan: exit %d, requests %d, result %q, stderr %q", code, calls.Load()-before, result.Kind, stderr)
	}
}

func TestStaticTodoDoesNotStopAI(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"notes.go": "package sample\nfunc example() {\n // TODO check this later\n}\n"})
	config, calls := staticLocalProvider(t)
	code, out, stderr := invokeStaticWorkflow(t, "review", "--repo", repo, "--base", "HEAD^", "--config", config, "--no-fallback", "--stop-before-ai-on", "warning")
	report := readStaticCombinedTest(t, out)
	if code != 0 || calls.Load() != 1 || report.AI == nil || len(report.StaticFindings) != 1 ||
		testValue(report.StaticFindings[0].RuleID) != "TODO_FIXME" || testValue(report.StaticFindings[0].Severity) != "info" {
		t.Fatalf("informational TODO should allow AI: exit %d, requests %d, static %+v, stderr %q", code, calls.Load(), report.Static, stderr)
	}
}

func TestTopLevelBranchesStopBeforeAI(t *testing.T) {
	for _, tc := range []struct{ name, source string }{
		{"module", "const raw: string = 'bad'\ntry { JSON.parse(raw) } catch {}\nif (raw) {}\n"},
		{"function", "function run(raw: string) {\ntry { JSON.parse(raw) } catch {}\nif (raw) {}\n}\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			repo := staticTestRepository(t, map[string]string{"main.ts": tc.source})
			cfg, calls := staticLocalProvider(t)
			code, out, stderr := invokeStaticWorkflow(t, "review", "--repo", repo, "--base", "HEAD^",
				"--config", cfg, "--stop-before-ai-on", "warning")
			got := readStaticCombinedTest(t, out)
			rules := map[string]int{}
			for _, f := range got.StaticFindings {
				rules[testValue(f.RuleID)]++
			}
			if code != 10 || calls.Load() != 0 || testValue(got.AIReason) != "stopped_before_ai" || len(rules) != 2 ||
				rules["EMPTY_CATCH"] != 1 || rules["EMPTY_CONDITIONAL_BLOCK"] != 1 {
				t.Fatalf("exit %d, calls %d, reason %s, findings %+v, stderr %q", code, calls.Load(), testValue(got.AIReason), got.StaticFindings, stderr)
			}
		})
	}
}

func TestDuplicateStringsStopOnlyWithWarningOverride(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	repo := staticTestRepository(t, map[string]string{"sample.go": "package sample\nvar a = \"arrival marker\"\nvar b = \"arrival marker\"\nvar c = \"arrival marker\"\n"})
	cfg, calls := staticLocalProvider(t)
	args := []string{"review", "--repo", repo, "--base", "HEAD^", "--config", cfg, "--stop-before-ai-on", "warning"}
	code, data, diagnostic := invokeStaticWorkflow(t, args...)
	result := readStaticCombinedTest(t, data)
	if code != 0 || calls.Load() != 1 || len(result.StaticFindings) != 2 || testValue(result.StaticFindings[0].Severity) != "info" {
		t.Fatalf("exit %d, HTTP %d, result %+v, diagnostic %q", code, calls.Load(), result, diagnostic)
	}
	writeStaticTestConfig(t, cwd, "severity.duplicate_string_literals = 'warning'\n")
	code, data, diagnostic = invokeStaticWorkflow(t, args...)
	result = readStaticCombinedTest(t, data)
	if code != 10 || calls.Load() != 1 || testValue(result.AIReason) != "stopped_before_ai" {
		t.Fatalf("exit %d, HTTP %d, result %+v, diagnostic %q", code, calls.Load(), result, diagnostic)
	}
}
