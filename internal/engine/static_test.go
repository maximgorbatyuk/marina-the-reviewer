package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func TestStaticBeforeAI(t *testing.T) {
	snapshot, cwd := staticStageFixture(t)
	ctx := t.Context()
	directory := filepath.Join(t.TempDir(), "run")
	var calls atomic.Int32
	var checked []string
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		calls.Add(1)
		raw, err := os.ReadFile(filepath.Join(directory, "plan.json"))
		var saved Plan
		if err != nil || json.Unmarshal(raw, &saved) != nil || saved.Static == nil || saved.Static.Decision != AIContinue {
			t.Errorf("static stage was not recorded before the request: %v", err)
		}
		body, err := io.ReadAll(request.Body)
		if err != nil || bytes.Contains(body, []byte("StaticReviewResult")) || bytes.Contains(body, []byte("MAX_LINE_LENGTH")) {
			t.Errorf("unexpected static data in the provider request: %v", err)
		}
		response, err := json.Marshal(map[string]any{"checkedBlockIds": checked, "findings": []any{}, "strengths": []any{}, "unconfirmedDependencies": []any{}})
		if err != nil {
			t.Error(err)
		}
		if err = json.NewEncoder(writer).Encode(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": string(response)}, "finish_reason": "stop"}}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	cfg, route := routeFor(t, server.URL, "")
	stage, err := ResolveStaticStage(ctx, snapshot, cwd, ModeAll, "", nil)
	if err != nil || stage == nil || !stage.AIAllowed() || !stage.Report.MeetsSeverity(staticanalysis.Warning) {
		t.Fatalf("before AI: stage=%+v error=%v", stage, err)
	}
	stopped, err := ResolveStaticStage(ctx, snapshot, cwd, ModeAll, staticanalysis.Warning, nil)
	if err != nil || stopped == nil || stopped.AIAllowed() || stopped.Decision != AIStopped {
		t.Fatalf("stop threshold: stage=%+v error=%v", stopped, err)
	}
	local, err := ResolveStaticStage(ctx, snapshot, cwd, ModeStatic, "", nil)
	if err != nil || local == nil || local.AIAllowed() || local.Decision != AILocalOnly {
		t.Fatalf("static only: stage=%+v error=%v", local, err)
	}
	plan, err := BuildContext(ctx, WrapSnapshot(snapshot, nil), route, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, blocked := range []*StaticStage{stopped, local} {
		plan.AttachStaticStage(blocked)
		if _, err = Run(ctx, plan, cfg, directory); err == nil || calls.Load() != 0 {
			t.Fatalf("blocked stage entered execution: %v", err)
		}
	}
	if _, err = os.Stat(directory); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("blocked stage created execution state: %v", err)
	}
	for _, batch := range plan.Prepared.Batches {
		for _, block := range batch.Input.Batch.Blocks {
			checked = append(checked, block.ID)
		}
	}
	plan.AttachStaticStage(stage)
	result, err := Run(ctx, plan, cfg, directory)
	if err != nil || result.Status != "complete" || calls.Load() != 1 {
		t.Fatalf("combined run: status=%q calls=%d error=%v", result.Status, calls.Load(), err)
	}
	t.Run("archive recovery", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(cwd, ".marinadoreview", "config.toml"), []byte("unparseable = ["), 0600); err != nil {
			t.Fatal(err)
		}
		archive, err := ExportArchive(directory)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "archive.json")
		if err = archive.Write(path); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var restored struct {
			Static *StaticStage `json:"static"`
			Result Result       `json:"result"`
		}
		if err = json.Unmarshal(data, &restored); err != nil {
			t.Fatal(err)
		}
		if restored.Static == nil || restored.Static.Digest != stage.Digest || restored.Result.Kind != "ReviewResult" || calls.Load() != 1 {
			t.Fatal("archive did not preserve static and AI results without repeating inference")
		}
		if err = restored.Static.ValidateContext(t.Context(), snapshot.BaseSha, snapshot.StartSha, snapshot.HeadSha, snapshot.ManifestSha256); err != nil {
			t.Fatal(err)
		}
	})
}

func TestStaticPlanResume(t *testing.T) {
	snapshot, cwd := staticStageFixture(t)
	ctx := t.Context()
	stage, err := ResolveStaticStage(ctx, snapshot, cwd, ModeAll, staticanalysis.Error, nil)
	if err != nil || stage == nil || !stage.AIAllowed() {
		t.Fatalf("create stage: %+v %v", stage, err)
	}
	if err = os.WriteFile(filepath.Join(cwd, ".marinadoreview", "config.toml"), []byte("unparseable = ["), 0600); err != nil {
		t.Fatal(err)
	}
	saved, err := ResolveStaticStage(ctx, snapshot, cwd, "", "", stage)
	if err != nil || saved == nil || saved.Digest != stage.Digest || saved.StopBeforeAI != staticanalysis.Error {
		t.Fatalf("resume used current settings: %+v %v", saved, err)
	}
	if _, err = ResolveStaticStage(ctx, snapshot, cwd, ModeAll, staticanalysis.Warning, stage); err == nil {
		t.Fatal("resume accepted a different stop threshold")
	}
	if _, err = ResolveStaticStage(ctx, snapshot, cwd, ModeAI, "", stage); err == nil {
		t.Fatal("resume accepted a mode that bypasses the saved stage")
	}
	if _, err = ResolveStaticStage(ctx, snapshot, cwd, ModeAll, "", nil); !errors.Is(err, ErrStaticConfiguration) {
		t.Fatalf("new stage must check current settings: %v", err)
	}
	if legacy, err := ResolveStaticStage(ctx, snapshot, cwd, ModeAI, "", nil); err != nil || legacy != nil {
		t.Fatalf("legacy AI inspected local options: %+v %v", legacy, err)
	}
	_, route := routeFor(t, "http://127.0.0.1", "")
	plan, err := BuildContext(ctx, WrapSnapshot(snapshot, nil), route, "")
	if err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(plan)
	if err != nil || bytes.Contains(legacy, []byte(`"static":`)) {
		t.Fatalf("legacy plan changed shape: %v", err)
	}
	plan.AttachStaticStage(saved)
	payload, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var restored Plan
	if err = json.Unmarshal(payload, &restored); err != nil {
		t.Fatal(err)
	}
	if err = restored.ValidateContext(ctx); err != nil {
		t.Fatalf("saved plan validation: %v", err)
	}
	for _, rules := range restored.Static.Report.Policy.Rules {
		delete(rules, staticanalysis.MaxBooleanOperators)
	}
	restored.Static.Report.PolicySha256 = restored.Static.Report.Policy.Hash()
	restored.Static.Digest, err = restored.Static.digestContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = restored.ValidateContext(ctx); err != nil {
		t.Fatalf("saved policy was required to include later rules: %v", err)
	}
	restored.Static.Decision = AIStopped
	restored.Static.Digest, err = restored.Static.digestContext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err = restored.ValidateContext(ctx); err == nil {
		t.Fatal("inconsistent decision accepted after calculating a new digest")
	}
	if err = json.Unmarshal(payload, &restored); err != nil {
		t.Fatal(err)
	}
	restored.Static.Report.PolicySha256 = strings.Repeat("a", 64)
	if err = restored.ValidateContext(ctx); err == nil {
		t.Fatal("changed policy identity accepted")
	}
	restored.Static = saved
	restored.Document.ManifestSha256 = strings.Repeat("b", 64)
	if err = restored.ValidateContext(ctx); err == nil {
		t.Fatal("static stage accepted for a different snapshot")
	}
}

func staticStageFixture(t *testing.T) (review.Snapshot, string) {
	t.Helper()
	repository, base := selfReviewRepository(t)
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repository, Base: base, ExactBase: true})
	if err != nil {
		t.Fatal(err)
	}
	cwd := t.TempDir()
	directory := filepath.Join(cwd, ".marinadoreview")
	if err = os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(directory, "config.toml"), []byte("max_line_length = 1\nseverity.max_line_length = \"warning\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return snapshot, cwd
}
