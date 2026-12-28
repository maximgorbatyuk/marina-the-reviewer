package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func recoveryDocument() review.Document {
	d := document()
	d.Blocks = nil
	for i := 0; i < 16; i++ {
		block := document().Blocks[0]
		block.ID = fmt.Sprintf("b%d", i+1)
		block.OriginalBlockID = block.ID
		block.FilePath = fmt.Sprintf("file%d.go", i+1)
		block.Head.Path = block.FilePath
		block.Head.Content = strings.Repeat("source ", 450)
		d.Blocks = append(d.Blocks, block)
	}
	return d
}

func recoveryOutput(ids []string, padding string) string {
	dependencies := []string{}
	if padding != "" {
		dependencies = append(dependencies, padding)
	}
	raw, _ := json.Marshal(map[string]any{"checkedBlockIds": ids, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": dependencies})
	return string(raw)
}

func recoveryResponse(w http.ResponseWriter, content string) {
	_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]string{"content": content}, "finish_reason": "stop"}}})
}

func recoveryRequest(t *testing.T, r *http.Request) ([]string, string) {
	t.Helper()
	var request struct {
		Model        string `json:"model"`
		OutputTokens int    `json:"max_tokens"`
		Messages     []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
		t.Errorf("invalid request: %v", err)
		return nil, ""
	}
	if request.Model != "primary-model" || request.OutputTokens != 1024 {
		t.Errorf("model or output reserve changed: %s/%d", request.Model, request.OutputTokens)
	}
	var input struct {
		Batch struct {
			Blocks []struct {
				ID string `json:"id"`
			} `json:"blocks"`
		} `json:"batch"`
	}
	if err := json.NewDecoder(strings.NewReader(request.Messages[1].Content)).Decode(&input); err != nil {
		t.Errorf("invalid batch input: %v", err)
	}
	ids := []string{}
	for _, block := range input.Batch.Blocks {
		ids = append(ids, block.ID)
	}
	return ids, request.Messages[1].Content
}

func recoveryPlan(t *testing.T, endpoint string, attempts int) (config.Config, Plan) {
	t.Helper()
	cfg, _ := routeFor(t, endpoint, "")
	profile := cfg.Profiles["primary"]
	profile.MaximumOutputTokens = 1024
	profile.MaximumAttempts = attempts
	cfg.Profiles["primary"] = profile
	route, err := config.ResolveRouting(cfg, config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := BuildDocument(recoveryDocument(), route, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Prepared.Batches) != 1 {
		t.Fatalf("expected one initial batch, got %d", len(plan.Prepared.Batches))
	}
	return cfg, plan
}

func TestCorrectionBudgetOverflowReplansWithCompleteCoverage(t *testing.T) {
	var calls atomic.Int32
	oversized := recoveryOutput([]string{"b1"}, strings.Repeat("detail ", 30000))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids, _ := recoveryRequest(t, r)
		switch calls.Add(1) {
		case 1:
			recoveryResponse(w, oversized)
		case 2:
			recoveryResponse(w, recoveryOutput([]string{}, ""))
		default:
			recoveryResponse(w, recoveryOutput(ids, ""))
		}
	}))
	defer server.Close()
	cfg, plan := recoveryPlan(t, server.URL, 1)
	root := plan.Prepared.Batches[0]
	if count := review.CountTokens(root.SystemPrompt, root.UserPrompt+oversized, review.ResponseSchema()); count.TemplatedInputTokens <= root.Budget.AvailableUserInputTokens {
		t.Fatal("fixture correction fits the original budget")
	}
	directory := filepath.Join(t.TempDir(), "run")
	result, err := Run(context.Background(), plan, cfg, directory)
	if err != nil || result.Status != "complete" || len(result.Result.CheckedBlockIDs) != len(plan.Document.Blocks) {
		t.Fatalf("recovery did not retain all blocks: status=%s checked=%d error=%v", result.Status, len(result.Result.CheckedBlockIDs), err)
	}
	archive, err := ExportArchive(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(archive.Works) < 3 || !archive.Works[0].Superseded {
		t.Fatal("failed parent has no replacement lineage")
	}
	corrections := 0
	var expectedSchema any
	if err := json.Unmarshal(review.ResponseSchema(), &expectedSchema); err != nil {
		t.Error(err)
	}
	for _, attempt := range archive.Attempts {
		var schema any
		if err := json.Unmarshal(attempt.Schema, &schema); err != nil {
			t.Error(err)
		}
		if attempt.Provider != "primary" || attempt.Model != "primary-model" || !reflect.DeepEqual(schema, expectedSchema) {
			t.Fatal("recovery changed the provider or response schema")
		}
		if attempt.Phase == "correction" {
			corrections++
		}
	}
	if corrections != 1 {
		t.Fatalf("unsent parent correction consumed the child allowance: %d", corrections)
	}
	for _, child := range archive.Works[1:] {
		if child.ParentWorkID != archive.Works[0].WorkID || child.Prepared.ReplanDepth != 1 || child.Prepared.EstimatedInputTokens >= root.EstimatedInputTokens || child.Prepared.MaximumOutputTokens != root.MaximumOutputTokens || child.Prepared.SystemPrompt != root.SystemPrompt || child.Result == nil {
			t.Fatal("replacement changed the source contract or failed to complete")
		}
	}
	before := calls.Load()
	if _, err = Run(context.Background(), plan, cfg, directory); err != nil || calls.Load() != before {
		t.Fatalf("resume repeated completed recovery: %v", err)
	}
}

func TestCorrectionBudgetReplanRetainsDepthLimit(t *testing.T) {
	var calls atomic.Int32
	oversized := recoveryOutput([]string{}, strings.Repeat("detail ", 30000))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		recoveryResponse(w, oversized)
	}))
	defer server.Close()
	cfg, plan := recoveryPlan(t, server.URL, 1)
	directory := filepath.Join(t.TempDir(), "run")
	result, err := Run(context.Background(), plan, cfg, directory)
	if err == nil || result.Status == "complete" || len(result.Result.CheckedBlockIDs) != 0 {
		t.Fatal("exhausted recovery was reported complete")
	}
	archive, err := ExportArchive(directory)
	if err != nil {
		t.Fatal(err)
	}
	maximumDepth, failed := 0, 0
	for _, work := range archive.Works {
		maximumDepth = max(maximumDepth, work.Prepared.ReplanDepth)
		if !work.Superseded {
			failed++
			if !strings.HasPrefix(work.Failure, "recovery_budget:") {
				t.Fatalf("missing recovery failure: %s", work.Failure)
			}
		}
	}
	if maximumDepth != 3 || failed == 0 || int(calls.Load()) != len(archive.Works) {
		t.Fatalf("unexpected bounded recovery: depth=%d failed=%d calls=%d works=%d", maximumDepth, failed, calls.Load(), len(archive.Works))
	}
	before := calls.Load()
	if _, err = Run(context.Background(), plan, cfg, directory); err == nil || calls.Load() != before {
		t.Fatal("resume repeated exhausted recovery")
	}
}

func TestCorrectionBudgetReplanRetainsRequestAttemptLimit(t *testing.T) {
	var calls atomic.Int32
	oversized := recoveryOutput([]string{}, strings.Repeat("detail ", 30000))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) == 1 {
			recoveryResponse(w, oversized)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	cfg, plan := recoveryPlan(t, server.URL, 2)
	directory := filepath.Join(t.TempDir(), "run")
	result, err := Run(context.Background(), plan, cfg, directory)
	if err == nil || result.Status == "complete" {
		t.Fatal("exhausted request attempts were reported complete")
	}
	archive, err := ExportArchive(directory)
	if err != nil {
		t.Fatal(err)
	}
	if len(archive.Works) < 3 || int(calls.Load()) != 1+2*(len(archive.Works)-1) {
		t.Fatalf("unexpected request bound: calls=%d works=%d", calls.Load(), len(archive.Works))
	}
	for _, child := range archive.Works[1:] {
		if child.Superseded || child.Prepared.ReplanDepth != 1 || child.Result != nil || child.Failure == "" {
			t.Fatal("transport retries escaped the replacement attempt limit")
		}
	}
	before := calls.Load()
	if _, err = Run(context.Background(), plan, cfg, directory); err == nil || calls.Load() != before {
		t.Fatal("resume repeated exhausted request attempts")
	}
}

func TestContextReplanDoesNotResetSentCorrectionAllowance(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			recoveryResponse(w, recoveryOutput([]string{}, ""))
		case 2:
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"context_length_exceeded"}}`))
		default:
			_, _ = w.Write([]byte(`{"choices":[]}`))
		}
	}))
	defer server.Close()
	cfg, plan := recoveryPlan(t, server.URL, 1)
	directory := filepath.Join(t.TempDir(), "run")
	var progress []Progress
	result, err := RunObserved(context.Background(), plan, cfg, directory, func(event Progress) {
		progress = append(progress, event)
	})
	if err == nil || result.Status == "complete" {
		t.Fatal("invalid child output was reported complete")
	}
	archive, err := ExportArchive(directory)
	if err != nil {
		t.Fatal(err)
	}
	corrections := 0
	for _, attempt := range archive.Attempts {
		if attempt.Phase == "correction" {
			corrections++
		}
	}
	if len(archive.Works) < 3 || corrections != 1 || int(calls.Load()) != len(archive.Works)+1 {
		t.Fatalf("sent correction allowance reset: works=%d corrections=%d calls=%d", len(archive.Works), corrections, calls.Load())
	}
	splits := 0
	for _, event := range progress {
		if event.Stage == "split" {
			splits++
			if event.Completed != 0 || event.Total != len(archive.Works)-1 || event.Role != "primary" {
				t.Fatalf("split progress does not describe the replacement work: %+v", event)
			}
		}
	}
	if splits != 1 {
		t.Fatalf("expected one split event after context overflow, got %d: %+v", splits, progress)
	}

}

func TestInvalidReviewOutputContractAndCorrection(t *testing.T) {
	const finding = `{"checkedBlockIds":["b1"],"strengths":[],"unconfirmedDependencies":[],"findings":[{"blockId":"b1","ruleId":"PACKAGE_NAME_CHANGED","invariantId":"STABLE_PACKAGE_NAME","severity":"Warning","title":"Package name changed","message":"Importers must update references after the package declaration changes.","confidence":1,"evidence":[{"blockId":"b1","revision":"head","startLine":1,"endLine":1,"quote":"package changed"}],"requiredSymbolIds":[],"graphEdgeIds":[]}]}`
	invalid := strings.Replace(finding, `"startLine":1,"endLine":1`, `"startLine":0,"endLine":0`, 1)
	for _, tt := range []struct{ name, backend, format string }{
		{"claude", "anthropic", "json_schema"},
		{"json-object", "openai-compatible", "json_object"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					System   string
					Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				system, user := body.System, ""
				for _, message := range body.Messages {
					switch message.Role {
					case "system":
						system = message.Content
					case "user":
						user = message.Content
					}
				}
				if strings.Count(system, `"$defs"`) != 1 || !strings.Contains(system, `"confidence"`) || !strings.Contains(system, `"minimum":1`) {
					t.Error("expected one complete canonical schema in the system prompt")
				}
				content := invalid
				if calls.Add(1) == 2 {
					if !strings.Contains(user, "/findings/0/evidence/0/endLine minimum") || !strings.Contains(user, "/findings/0/evidence/0/startLine minimum") {
						t.Error("correction omitted paths and keywords")
					}
					content = finding
				}
				if tt.backend == "anthropic" {
					_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]string{"type": "text", "text": content}}, "stop_reason": "end_turn"})
					return
				}
				recoveryResponse(w, content)
			}))
			defer server.Close()
			cfg, _ := routeFor(t, server.URL, "")
			profile := cfg.Profiles["primary"]
			profile.Backend, profile.ResponseFormat = tt.backend, tt.format
			if tt.backend == "anthropic" {
				t.Setenv("TEST_ANTHROPIC_TOKEN", "test-fixture")
				profile.APIKeyEnv = "TEST_ANTHROPIC_TOKEN"
			}
			cfg.Profiles["primary"] = profile
			route, err := config.ResolveRouting(cfg, config.Overrides{})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := BuildDocument(document(), route, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan.Prepared.Batches[0].SystemPrompt, `"$defs"`) {
				t.Error("initial text contract was not included in the prepared budget")
			}
			directory := filepath.Join(t.TempDir(), "run")
			result, err := Run(t.Context(), plan, cfg, directory)
			if err != nil || result.Status != "complete" || len(result.Result.Findings) != 1 || calls.Load() != 2 {
				t.Fatalf("expected a complete, source-validated finding after one correction: status=%s calls=%d findings=%d err=%v", result.Status, calls.Load(), len(result.Result.Findings), err)
			}
		})
	}
}

func TestPlaceholderCommentRecovery(t *testing.T) {
	const item = `{"blockId":"b1","ruleId":"BEHAVIOR","invariantId":"PACKAGE_NAME","severity":"Warning","title":%q,"message":%q,"confidence":1,"evidence":[{"blockId":"b1","revision":"head","startLine":1,"endLine":1,"quote":"package changed"}],"requiredSymbolIds":[],"graphEdgeIds":[]}`
	placeholder := fmt.Sprintf(item, "x", "x")
	finding := fmt.Sprintf(item, "Package renamed", "Update callers.")
	badEvidence := strings.Replace(finding, `"startLine":1`, `"startLine":0`, 1)
	blankStrength := strings.NewReplacer(
		`"severity":"Warning",`, "",
		`"startLine":1,"endLine":1,"quote":"package changed"`, `"startLine":0,"endLine":0,"quote":""`,
	).Replace(fmt.Sprintf(item, "", ""))
	output := func(items ...string) string {
		return `{"checkedBlockIds":["b1"],"findings":[` + strings.Join(items, ",") + `],"strengths":[],"unconfirmedDependencies":[]}`
	}
	for _, tt := range []struct {
		name, first, correction, status, diagnostic string
		calls, retained, rejected                   int
	}{
		{"single placeholder", output(placeholder), "", "partial", "/findings/0/title", 1, 0, 1},
		{"single placeholder with accepted finding", output(placeholder, finding), "", "partial", "/findings/0/title", 1, 1, 1},
		{"schema-invalid strength with accepted finding", strings.Replace(output(finding), `"strengths":[]`, `"strengths":[`+blankStrength+`]`, 1),
			"", "partial", "/strengths/0/evidence/0/startLine minimum", 1, 1, 1},
		{"missing coverage still corrects", strings.Replace(output(placeholder), `"checkedBlockIds":["b1"]`, `"checkedBlockIds":[]`, 1),
			output(finding), "complete", "/checkedBlockIds", 2, 1, 0},
		{"another item violates the schema", output(placeholder, badEvidence), output(finding), "complete", "/findings/1/evidence/0/startLine minimum", 2, 1, 0},
		{"multiple placeholders still correct", output(placeholder, placeholder), output(), "complete", "/findings/0/title", 2, 0, 0},
		{"multiple placeholders exhaust correction", output(placeholder, placeholder), output(placeholder, finding, placeholder), "partial", "/findings/0/title", 2, 1, 2},
		{"empty review", output(), "", "complete", "", 1, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct{ Messages []struct{ Content string } }
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Messages) != 1 {
					t.Errorf("invalid Anthropic request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				response := tt.first
				if calls.Add(1) > 1 {
					instructions, _, _ := strings.Cut(req.Messages[0].Content, "Prior response:")
					if tt.correction != "" && !strings.Contains(instructions, tt.diagnostic) {
						t.Errorf("correction omitted the rejection reason for %s", tt.diagnostic)
					}
					response = tt.correction
				}
				if err := json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]string{"type": "text", "text": response}}, "stop_reason": "end_turn"}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			cfg, _ := routeFor(t, server.URL, "")
			profile := cfg.Profiles["primary"]
			t.Setenv("TEST_ANTHROPIC_TOKEN", "test-fixture")
			profile.Backend, profile.APIKeyEnv = "anthropic", "TEST_ANTHROPIC_TOKEN"
			cfg.Profiles["primary"] = profile
			route, err := config.ResolveRouting(cfg, config.Overrides{})
			if err != nil {
				t.Fatal(err)
			}
			plan, err := BuildDocument(document(), route, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "run")
			result, runErr := Run(t.Context(), plan, cfg, dir)
			if result.Status != tt.status || len(result.Result.Findings) != tt.retained || int(calls.Load()) != tt.calls ||
				(tt.status == "complete" && runErr != nil) || (tt.status == "partial" && !errors.Is(runErr, ErrIncompleteReview)) {
				t.Fatalf("status=%s, findings=%+v, calls=%d, error=%v", result.Status, result.Result.Findings, calls.Load(), runErr)
			}
			for _, accepted := range result.Result.Findings {
				if accepted.Title != "Package renamed" {
					t.Errorf("retained an unexpected finding: %+v", accepted)
				}
			}
			archive, err := ExportArchive(dir)
			if err != nil {
				t.Fatal(err)
			}
			if tt.diagnostic != "" {
				first := archive.Attempts[0]
				if first.Code != "invalid_output" || first.Diagnostic == nil || !strings.Contains(first.Diagnostic.Message, tt.diagnostic) {
					t.Errorf("archive is missing the reason for rejecting %s: %+v", tt.diagnostic, first.Diagnostic)
				}
			}
			if tt.calls == 2 {
				correction := archive.Attempts[1]
				if correction.Phase != "correction" || !strings.Contains(correction.UserPrompt, tt.diagnostic) {
					t.Errorf("archive is missing the correction for %s", tt.diagnostic)
				}
			}
			if tt.status == "partial" {
				batch := archive.Result.Result
				if !reflect.DeepEqual(batch.CheckedBlockIDs, []string{"b1"}) || batch.RejectedItemCount != tt.rejected ||
					len(batch.Strengths) != 0 || !strings.Contains(strings.Join(batch.Limitations, "\n"), "empty or placeholder value") {
					t.Errorf("partial review lost coverage or the rejection reason: %+v", batch)
				}
				diagnostic := archive.Attempts[tt.calls-1].Diagnostic
				if diagnostic == nil || !strings.Contains(diagnostic.Message, "empty or placeholder value") {
					t.Errorf("archive attempt lost the placeholder diagnostic: %+v", diagnostic)
				}
			}
			resumed, resumeErr := Run(t.Context(), plan, cfg, dir)
			if resumed.Status != result.Status || !errors.Is(resumeErr, runErr) || int(calls.Load()) != tt.calls {
				t.Fatalf("resume changed the result or repeated inference: status=%s, calls=%d, error=%v", resumed.Status, calls.Load(), resumeErr)
			}
		})
	}
}

func TestInvalidReviewOutputSplitsAfterCorrection(t *testing.T) {
	const invalidStrength = `{"checkedBlockIds":[],"findings":[],"strengths":[{"blockId":"b1","title":"ok","message":"ok","evidence":[{"filePath":"a.go","line":1,"text":"synthetic"}]}],"unconfirmedDependencies":[]}`
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids, user := recoveryRequest(t, r)
		if calls.Add(1) <= 2 {
			if strings.Contains(user, "Prior response:") && (!strings.Contains(user, "/strengths/0 required") || !strings.Contains(user, "/strengths/0/evidence/0 required")) {
				t.Error("expected diagnostics for both the strength and its evidence")
			}
			recoveryResponse(w, invalidStrength)
			return
		}
		if len(ids) != 1 || strings.Contains(user, "Prior response:") {
			t.Error("expected smaller clean replacement requests")
		}
		recoveryResponse(w, recoveryOutput(ids, ""))
	}))
	defer server.Close()
	cfg, plan := recoveryPlan(t, server.URL, 1)
	document := plan.Document
	document.Blocks = document.Blocks[:2]
	for i := range document.Blocks {
		document.Blocks[i].Head.Content = "package changed"
	}
	plan, err := BuildDocument(document, plan.Route, "", nil)
	if err != nil || len(plan.Prepared.Batches) != 1 {
		t.Fatalf("expected one small initial batch: %v", err)
	}
	directory := filepath.Join(t.TempDir(), "run")
	result, err := Run(t.Context(), plan, cfg, directory)
	if err != nil || result.Status != "complete" || calls.Load() != 4 || !reflect.DeepEqual(result.Result.CheckedBlockIDs, []string{"b1", "b2"}) {
		t.Fatalf("expected full replacement coverage, got %s, checked=%d, calls=%d, err=%v", result.Status, len(result.Result.CheckedBlockIDs), calls.Load(), err)
	}
	before := calls.Load()
	if _, err = Run(t.Context(), plan, cfg, directory); err != nil || calls.Load() != before {
		t.Fatalf("resume repeated output recovery: %v", err)
	}
}

func TestInvalidReviewOutputCanUseExplicitFallback(t *testing.T) {
	for _, tCase := range []struct {
		name       string
		enabled    bool
		output     string
		diagnostic string
	}{
		{"default route keeps invalid output local", false, `{"wrong":"synthetic"}`, "checkedBlockIds"},
		{"opt-in permits schema failure fallback", true, `{"wrong":"synthetic"}`, "checkedBlockIds"},
		{"opt-in permits coverage failure fallback", true, recoveryOutput([]string{}, ""), "/checkedBlockIds"},
		{"opt-in permits blank block ID fallback", true, recoveryOutput([]string{" "}, ""), "/checkedBlockIds"},
	} {
		t.Run(tCase.name, func(t *testing.T) {
			var fallbackCalls atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct{ Messages []struct{ Content string } }
				if err := json.NewDecoder(r.Body).Decode(&request); err != nil || len(request.Messages) != 2 {
					t.Error("invalid primary request")
				} else if user := request.Messages[1].Content; strings.Contains(user, "Prior response:") {
					instructions, _, _ := strings.Cut(user, "Prior response:")
					if !strings.Contains(instructions, tCase.diagnostic) {
						t.Errorf("correction lacks the expected diagnostic %q", tCase.diagnostic)
					}
				}
				recoveryResponse(w, tCase.output)
			}))
			defer primary.Close()
			fallback := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fallbackCalls.Add(1)
				okModel(w)
			}))
			defer fallback.Close()
			cfg, route := routeFor(t, primary.URL, fallback.URL)
			if tCase.enabled {
				cfg.Routing.FallbackOn = []string{"invalid_output"}
				var err error
				route, err = config.ResolveRouting(cfg, config.Overrides{})
				if err != nil {
					t.Fatal(err)
				}
			}
			plan, err := BuildDocument(document(), route, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			directory := filepath.Join(t.TempDir(), "run")
			result, err := Run(t.Context(), plan, cfg, directory)
			if tCase.enabled {
				if err != nil || result.Status != "complete" || fallbackCalls.Load() != 1 || len(result.Attempts) != 3 {
					t.Fatalf("fallback did not complete the batch: %s, %d, %v", result.Status, fallbackCalls.Load(), err)
				}
			} else if err == nil || result.Status != "failed" || fallbackCalls.Load() != 0 || !strings.Contains(strings.Join(result.Result.Limitations, "\n"), tCase.diagnostic) {
				t.Fatalf("expected failure with a safe diagnostic: %s, %d, %v, %v", result.Status, fallbackCalls.Load(), err, result.Result.Limitations)
			}
		})
	}
}

func TestLegacyPlanAddsResponseContractWithoutChangingSavedPlan(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) != 2 || !strings.Contains(body.Messages[0].Content, `"$defs"`) {
			t.Error("expected a contracted request for a legacy plan")
		}
		calls.Add(1)
		okModel(w)
	}))
	defer server.Close()
	cfg, route := routeFor(t, server.URL, "")
	plan, err := BuildDocument(document(), route, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	plan.Prepared, err = review.Plan(document(), options(route.Primary, "", nil))
	if err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(plan)
	if err != nil || strings.Contains(plan.Prepared.Batches[0].SystemPrompt, `"$defs"`) {
		t.Fatalf("invalid legacy plan fixture: %v", err)
	}
	directory := filepath.Join(t.TempDir(), "run")
	for range 2 {
		result, err := Run(t.Context(), plan, cfg, directory)
		if err != nil || result.Status != "complete" || calls.Load() != 1 {
			t.Fatalf("expected one completed request across resumes: %s, %d, %v", result.Status, calls.Load(), err)
		}
	}
	after, err := json.Marshal(plan)
	if err != nil || string(before) != string(after) {
		t.Fatal("execution modified the legacy plan")
	}
}

func TestExhaustedOutputRecoveryPreservesCompletedBatch(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ids, _ := recoveryRequest(t, r)
		calls.Add(1)
		if len(ids) == 1 && ids[0] == "b1" {
			recoveryResponse(w, recoveryOutput(ids, ""))
		} else {
			recoveryResponse(w, `{"notAnOutput":true}`)
		}
	}))
	defer server.Close()
	cfg, _ := routeFor(t, server.URL, "")
	profile := cfg.Profiles["primary"]
	profile.ContextLength = 32000
	profile.MaximumOutputTokens = 1024
	cfg.Profiles["primary"] = profile
	route, err := config.ResolveRouting(cfg, config.Overrides{})
	if err != nil {
		t.Fatal(err)
	}
	doc := recoveryDocument()
	doc.Blocks = doc.Blocks[:2]
	for i := range doc.Blocks {
		doc.Blocks[i].Head.Content = strings.Repeat("a", 25000)
	}
	plan, err := BuildDocument(doc, route, "", nil)
	if err != nil || len(plan.Prepared.Batches) != 2 {
		t.Fatalf("expected two isolated initial batches: %v", err)
	}
	directory := filepath.Join(t.TempDir(), "run")
	for range 2 {
		result, err := Run(t.Context(), plan, cfg, directory)
		limitations := strings.Join(result.Result.Limitations, "\n")
		if err == nil || result.Status != "partial" || !reflect.DeepEqual(result.Result.CheckedBlockIDs, []string{"b1"}) || !strings.Contains(limitations, "unchecked blocks: b2") || calls.Load() != 3 {
			t.Fatalf("incomplete coverage was lost or repeated: %s, checked=%v, calls=%d, err=%v", result.Status, result.Result.CheckedBlockIDs, calls.Load(), err)
		}
	}
}
