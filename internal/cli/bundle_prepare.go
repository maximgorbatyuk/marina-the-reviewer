package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func (r bundleReview) prepareStatic(ctx context.Context) (*engine.StaticStage, bool, string, error) {
	a := r.args
	stop := staticanalysis.Severity(a.stopBeforeAI)
	cwd, err := os.Getwd()
	if err != nil {
		return nil, false, phaseConfiguration, err
	}
	if err = guardStaticOutput(cwd, a.output, a.archiveOutput); err != nil {
		return nil, false, phaseArguments, err
	}
	if r.resumingStatic {
		stage, failurePhase, err := r.resumeStatic(ctx, stop)
		return stage, stage != nil, failurePhase, err
	}
	return r.buildStatic(ctx, cwd, stop)
}

func (r bundleReview) resumeStatic(ctx context.Context, stop staticanalysis.Severity,
) (*engine.StaticStage, string, error) {
	if r.bundle.Manifest.RepositorySHA256 != review.Hash(r.repository) {
		return nil, phaseIdentity, errors.New("saved bundle belongs to a different source repository")
	}
	var stage *engine.StaticStage
	err := r.phase(phaseStaticResume, func() error {
		var e error
		stage, e = r.bundle.StaticStageContext(ctx)
		return e
	})
	if err != nil {
		return nil, phaseStaticResume, err
	}
	if stage == nil || stage.Mode != r.mode || stop != "" && stage.StopBeforeAI != stop {
		return nil, phaseIdentity, errors.New("saved static mode or stop threshold differs from the invocation")
	}
	if r.bundle.Manifest.AIInvocationSHA256 == "" {
		if err := saveStaticBundleInvocation(ctx, r.bundle); err != nil {
			return nil, phaseIdentity, err
		}
	}
	return stage, "", nil
}

func (r bundleReview) buildStatic(ctx context.Context, cwd string, stop staticanalysis.Severity) (
	*engine.StaticStage, bool, string, error,
) {
	bundle := r.bundle
	var stage *engine.StaticStage
	if err := ensureNewBundle(bundle.Directory); err != nil {
		return nil, false, phaseIdentity, err
	}
	var source review.Snapshot
	if err := r.phase(phasePrepare, func() error {
		var e error
		source, e = review.Prepare(ctx, r.sourceOptions())
		return e
	}); err != nil {
		return nil, false, phasePrepare, err
	}
	committed := false
	if err := r.phase(phaseStatic, func() error {
		var e error
		stage, e = engine.ResolveStaticStage(ctx, source, cwd, r.mode, stop, nil)
		if e != nil {
			return e
		}
		if e = bundle.SaveStaticStageContext(ctx, engine.WrapSnapshot(source, nil), stage, r.repository); e != nil {
			return e
		}
		committed = true
		return saveStaticBundleInvocation(context.WithoutCancel(ctx), bundle)
	}); err != nil {
		return nil, committed, phaseStatic, err
	}
	return stage, true, "", nil
}

type bundleAIInputs struct {
	route  config.Route
	prompt string
	task   json.RawMessage
}

func (r bundleReview) runAI(ctx context.Context, in io.Reader, fail bundleFailure) int {
	a := r.args
	if a.apiKey != "" {
		return fail(phaseArguments, errors.New(bundleStoredCredentialsRequired))
	}
	cfg, route, err := routing(a)
	if err != nil {
		return fail(phaseConfiguration, &engine.ConfigurationError{Message: err.Error()})
	}
	if err := validateRouteOutputPaths(route, cfg, a); err != nil {
		return reportArgumentError(ctx, a, err, r.out, r.errOut)
	}
	prompt, task, err := readBundleTaskAndPrompt(a, in)
	if err != nil {
		return fail(phaseConfiguration, &engine.ConfigurationError{Message: err.Error()})
	}
	input := bundleAIInputs{route: route, prompt: prompt, task: task}
	return r.runAIPlan(ctx, cfg, input, fail)
}

func (r bundleReview) runAIPlan(ctx context.Context, cfg config.Config, input bundleAIInputs, fail bundleFailure) int {
	if failurePhase, err := r.saveRouting(ctx, input); err != nil {
		return fail(failurePhase, err)
	}
	plan, failurePhase, err := r.loadPlan(ctx, input)
	if err != nil {
		return fail(failurePhase, err)
	}
	if err := ctx.Err(); err != nil {
		return fail(phasePlan, err)
	}
	if err := validateRouteOutputPaths(plan.Route, cfg, r.args); err != nil {
		return reportArgumentError(ctx, r.args, err, r.out, r.errOut)
	}
	plan.Route.RuntimeSecrets = input.route.RuntimeSecrets
	return r.executePlan(ctx, plan, cfg, fail)
}

func readBundleTaskAndPrompt(a arguments, in io.Reader) (string, json.RawMessage, error) {
	read := func(path string) (json.RawMessage, error) {
		if path == stdioPath {
			data, err := io.ReadAll(io.LimitReader(in, runstore.MaximumDocumentBytes+1))
			if len(data) > runstore.MaximumDocumentBytes {
				return nil, errors.New("input exceeds its byte limit")
			}
			return data, err
		}
		return runstore.ReadBoundedFile(path, runstore.MaximumDocumentBytes)
	}
	prompt, err := loadPrompt(a, read)
	if err != nil {
		return "", nil, err
	}
	task, err := readWorkflowTask(a.taskFile, read)
	if err != nil {
		return "", nil, err
	}
	return prompt, task, nil
}

func (r bundleReview) loadPlan(ctx context.Context, input bundleAIInputs) (engine.Plan, string, error) {
	bundle := r.bundle
	_, hasPlan := bundle.Manifest.Entries[engine.EntryPlan]
	_, hasSnapshot := bundle.Manifest.Entries[engine.EntrySnapshot]
	if hasPlan && !hasSnapshot {
		return engine.Plan{}, phaseSnapshot, errors.New("saved plan has no source snapshot")
	}
	var err error
	if !hasPlan {
		if _, err = bundle.RecoverPlanMetadataContext(ctx); err != nil {
			return engine.Plan{}, phasePlan, err
		}
	}
	var plan engine.Plan
	if _, ok := bundle.Manifest.Entries[engine.EntryPlan]; ok {
		err = r.phase(phaseResume, func() error {
			var e error
			plan, e = bundle.LoadPlanContext(ctx)
			return e
		})
		if err != nil {
			return engine.Plan{}, phaseResume, err
		}
		return plan, "", nil
	}
	if _, err = os.Lstat(filepath.Join(bundle.Directory, bundleExecutionDir)); err == nil {
		return engine.Plan{}, phaseIdentity, errors.New("saved execution has no committed plan; it must not be rebuilt")
	} else if !errors.Is(err, os.ErrNotExist) {
		return engine.Plan{}, phaseIdentity, err
	}
	return r.buildPlan(ctx, input)
}

func (r bundleReview) buildPlan(ctx context.Context, input bundleAIInputs) (engine.Plan, string, error) {
	snapshot, failurePhase, err := r.loadSnapshot(ctx, input.task)
	if err != nil {
		return engine.Plan{}, failurePhase, err
	}
	if r.stage != nil {
		snapshot.Task = input.task
	}
	document, err := r.loadDocument(ctx, snapshot)
	if err != nil {
		return engine.Plan{}, phaseAnalysis, err
	}
	err = r.phase(phasePlan, func() error {
		var plan engine.Plan
		var e error
		plan, e = engine.BuildDocumentContext(ctx, document, input.route, input.prompt, snapshot.Task)
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		plan.DeadlineSeconds = r.policyLimits.DeadlineSeconds
		plan.RunID, plan.PassID = r.bundle.Manifest.RunID, r.bundle.Manifest.PassID
		plan.AttachStaticStage(r.stage)
		return r.bundle.SavePlanContext(ctx, plan)
	})
	if err != nil {
		return engine.Plan{}, phasePlan, err
	}
	plan, err := r.bundle.LoadPlanContext(ctx)
	if err != nil {
		return engine.Plan{}, phasePlan, err
	}
	return plan, "", nil
}

func (r bundleReview) loadSnapshot(ctx context.Context, task json.RawMessage) (engine.Snapshot, string, error) {
	var snapshot engine.Snapshot
	if _, ok := r.bundle.Manifest.Entries[engine.EntrySnapshot]; ok {
		err := r.phase(phaseSnapshot, func() error {
			var e error
			snapshot, e = r.bundle.SnapshotContext(ctx)
			return e
		})
		if err != nil {
			return engine.Snapshot{}, phaseSnapshot, err
		}
		return snapshot, "", nil
	}
	err := r.phase(phasePrepare, func() error {
		source, e := review.Prepare(ctx, r.sourceOptions())
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		snapshot = engine.WrapSnapshot(source, task)
		return r.bundle.SaveSnapshotContext(ctx, snapshot)
	})
	if err != nil {
		return engine.Snapshot{}, phasePrepare, err
	}
	return snapshot, "", nil
}

func (r bundleReview) sourceOptions() review.PrepareOptions {
	a := r.args
	return review.PrepareOptions{
		Repository: r.repository, Base: a.baseSHA, Start: a.startSHA, Head: a.headSHA, ExactBase: true,
	}
}

func (r bundleReview) loadDocument(ctx context.Context, snapshot engine.Snapshot) (review.Document, error) {
	bundle := r.bundle
	var err error
	var document review.Document
	if _, ok := bundle.Manifest.Entries[engine.EntryDocument]; ok {
		err = r.phase(phaseAnalysisResume, func() error {
			saved, e := bundle.SharedDocumentContext(ctx)
			document = saved.Document
			return e
		})
	} else {
		if bundle.Manifest.SelectionVersion < 1 || bundle.Manifest.SelectionVersion > review.CurrentSelectionVersion {
			return review.Document{}, errors.New("saved selection policy requires its original analyzer; " +
				"a new policy must not rebuild this invocation")
		}
		err = r.phase(phaseAnalysis, func() error {
			var e error
			document, e = review.AnalyzeSelectionContext(ctx, snapshot.Snapshot, bundle.Manifest.SelectionVersion)
			return e
		})
	}
	return document, err
}
