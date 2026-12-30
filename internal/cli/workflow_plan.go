package cli

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func reviewSourceOptions(a arguments) (review.PrepareOptions, error) {
	exact := a.baseSHA != "" || a.startSHA != "" || a.headSHA != ""
	if exact && (a.baseSHA == "" || a.startSHA == "" || a.headSHA == "") {
		return review.PrepareOptions{}, errors.New("exact replay requires --base-sha, --start-sha and --head-sha")
	}
	opts := review.PrepareOptions{Repository: a.repo, Base: a.base, Start: a.start, Head: a.head}
	if a.baseSHA != "" {
		opts.Base = a.baseSHA
		opts.Start = a.startSHA
		opts.Head = a.headSHA
		opts.ExactBase = true
	}
	return opts, nil
}

func (w nativeWorkflow) prepareReview(ctx context.Context, command string, mode engine.ReviewMode,
	staticCWD string,
) int {
	startedAt := time.Now()
	opts, err := reviewSourceOptions(w.args)
	if err != nil {
		return w.fail(err, 2)
	}
	snap, e := review.Prepare(ctx, opts)
	if e != nil {
		return w.fail(e, 5)
	}
	var stage *engine.StaticStage
	if command == commandReview && mode != engine.ModeAI {
		stage, e = engine.ResolveStaticStage(ctx, snap, staticCWD, mode,
			staticanalysis.Severity(w.args.stopBeforeAI), nil)
		if e != nil {
			return w.fail(e, staticFailureCode(e))
		}
		if !stage.AIAllowed() {
			return finishLocalReview(ctx, snap, stage, startedAt, w.args, w.out, w.errOut)
		}
	}
	var reportSource *htmlReviewSource
	if w.args.withUI {
		reportSource = &htmlReviewSource{snapshot: snap, startedAt: startedAt}
	}
	failReview := func(err error, code int, reason string) int {
		if stage != nil {
			return failAfterStatic(ctx, stage, reportSource, reason, err, code, w.args, w.out, w.errOut)
		}
		return w.fail(err, code)
	}
	task, e := readWorkflowTask(w.args.taskFile, w.read)
	if e != nil {
		return failReview(e, 2, "task_invalid")
	}
	snapshot := engine.WrapSnapshot(snap, task)
	if command == commandPrepare {
		return w.publish(ctx, snapshot)
	}
	return w.reviewSnapshot(ctx, snapshot, stage, reportSource, failReview)
}

func (w nativeWorkflow) reviewSnapshot(ctx context.Context, snapshot engine.Snapshot, stage *engine.StaticStage,
	reportSource *htmlReviewSource, failReview func(error, int, string) int) int {
	a := w.args
	cfg, route, e := routing(a)
	if e != nil {
		return failReview(e, 2, reasonProviderConfigurationFailed)
	}
	if err := validateRouteOutputPaths(route, cfg, a); err != nil {
		return w.fail(err, 2)
	}
	prompt, e := loadPrompt(a, w.read)
	if e != nil {
		return failReview(e, 2, reasonPromptInvalid)
	}
	plan, e := engine.BuildContext(ctx, snapshot, route, prompt)
	if e != nil {
		return failReview(e, 5, reasonPlanningFailed)
	}
	plan.AttachStaticStage(stage)
	return w.runPlan(ctx, plan, cfg, reportSource)
}

func readWorkflowTask(path string, read workflowInput) (json.RawMessage, error) {
	if path == "" {
		return nil, nil
	}
	data, err := read(path)
	if err != nil || !json.Valid(data) {
		return nil, errors.New("task must be valid JSON")
	}
	return data, nil
}

func staticFailureCode(err error) int {
	if errors.Is(err, engine.ErrStaticConfiguration) {
		return 2
	}
	return 5
}

type planInput struct {
	kind     string
	raw      json.RawMessage
	snapshot engine.Snapshot
}

func (w nativeWorkflow) buildPlan(ctx context.Context, mode engine.ReviewMode, staticCWD string) int {
	a := w.args
	raw, e := w.read(a.input)
	if e != nil {
		return w.fail(e, 5)
	}
	var header struct{ Kind string }
	if json.Unmarshal(raw, &header) != nil {
		return w.fail(errors.New("invalid input JSON"), 5)
	}
	var snapshot engine.Snapshot
	var stage *engine.StaticStage
	if header.Kind == kindReviewSnapshot {
		if json.Unmarshal(raw, &snapshot) != nil || snapshot.SchemaVersion != 1 ||
			snapshot.Compatibility != engine.Contract() {
			return w.fail(errors.New("invalid snapshot"), 5)
		}
	}
	if mode == engine.ModeAll {
		if header.Kind != kindReviewSnapshot {
			return w.fail(errors.New("plan --mode all requires a ReviewSnapshot with full pinned sources"), 2)
		}
		stage, e = engine.ResolveStaticStage(
			ctx, snapshot.Snapshot, staticCWD, mode, staticanalysis.Severity(a.stopBeforeAI), nil,
		)
		if e != nil {
			return w.fail(e, staticFailureCode(e))
		}
		if !stage.AIAllowed() {
			return finishLocalReview(ctx, snapshot.Snapshot, stage, time.Now(), a, w.out, w.errOut)
		}
	}
	failPlan := func(err error, code int, reason string) int {
		if stage != nil {
			return failAfterStatic(ctx, stage, nil, reason, err, code, a, w.out, w.errOut)
		}
		return w.fail(err, code)
	}
	return w.planFromInput(ctx, planInput{kind: header.Kind, raw: raw, snapshot: snapshot}, stage, failPlan)
}

func (w nativeWorkflow) planFromInput(ctx context.Context, input planInput, stage *engine.StaticStage,
	failPlan func(error, int, string) int) int {
	a := w.args
	cfg, route, e := routing(a)
	if e != nil {
		return failPlan(e, 2, reasonProviderConfigurationFailed)
	}
	if err := validateRouteOutputPaths(route, cfg, a); err != nil {
		return w.fail(err, 2)
	}
	if route.Primary.Auth.Kind == "ephemeral" {
		err := errors.New("saved plans require --api-key-env or --api-key-file; use review for a one-time --api-key")
		return failPlan(err, 2, reasonProviderConfigurationFailed)
	}
	prompt, e := loadPrompt(a, w.read)
	if e != nil {
		return failPlan(e, 2, reasonPromptInvalid)
	}
	plan, code, e := input.build(ctx, route, prompt)
	if code != 0 {
		return w.fail(e, code)
	}
	if e != nil {
		return failPlan(e, 5, reasonPlanningFailed)
	}
	plan.AttachStaticStage(stage)
	var value any = plan
	if a.format == formatMarinaV3 {
		if a.batchIndex > 0 {
			if a.batchIndex > len(plan.Prepared.Batches) {
				return w.fail(errors.New("batch index exceeds plan"), 2)
			}
			value = plan.Prepared.Batches[a.batchIndex-1]
		} else {
			value = plan.Prepared
		}
	}
	return w.publish(ctx, value)
}

func (input planInput) build(ctx context.Context, route config.Route, prompt string,
) (engine.Plan, int, error) {
	var plan engine.Plan
	var e error
	switch input.kind {
	case kindReviewSnapshot:
		plan, e = engine.BuildContext(ctx, input.snapshot, route, prompt)
	case "ReviewPlan":
		return rebuildWorkflowPlan(ctx, input.raw, route, prompt)
	case kindReviewDocument:
		var doc engine.Document
		if json.Unmarshal(input.raw, &doc) != nil || doc.SchemaVersion != 1 || doc.Compatibility != engine.Contract() {
			return engine.Plan{}, 5, errors.New("invalid review document")
		}
		plan, e = engine.BuildDocumentContext(ctx, doc.Document, route, prompt, doc.Task)
	default:
		return engine.Plan{}, 5, errors.New("plan requires a native snapshot, document or plan")
	}
	return plan, 0, e
}

func rebuildWorkflowPlan(ctx context.Context, raw json.RawMessage, route config.Route, prompt string,
) (engine.Plan, int, error) {
	var old engine.Plan
	if json.Unmarshal(raw, &old) != nil || old.Compatibility != engine.Contract() ||
		(old.SchemaVersion != engine.AIPlanVersion && old.SchemaVersion != engine.StaticPlanVersion) {
		return engine.Plan{}, 5, errors.New("invalid plan")
	}
	if old.SchemaVersion == engine.StaticPlanVersion || old.Static != nil {
		return engine.Plan{}, 2, errors.New("run uses the saved static analysis; prepare a new snapshot to make another plan")
	}
	var task json.RawMessage
	if len(old.Prepared.Batches) > 0 {
		task = old.Prepared.Batches[0].Input.Task
	}
	if prompt == "" && len(old.Prepared.Batches) > 0 {
		prompt = old.Prepared.Batches[0].SystemPrompt
	}
	plan, err := engine.BuildDocumentContext(ctx, old.Document, route, prompt, task)
	return plan, 0, err
}
