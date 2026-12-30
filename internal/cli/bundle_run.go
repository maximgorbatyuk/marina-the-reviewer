package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
)

func (r bundleReview) recoverArchive(ctx context.Context, plan engine.Plan, executionDir string) (
	*engine.BundleArchive, error,
) {
	bundle := r.bundle
	_, err := os.Lstat(filepath.Join(executionDir, runStateFile))
	if err == nil {
		return recoverExecutionArchive(ctx, bundle, plan, executionDir)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if _, ok := bundle.Manifest.Entries[engine.EntryArchive]; ok {
		archive, e := bundle.PublicArchive(plan)
		if e != nil {
			return nil, e
		}
		return &archive, nil
	}
	pending := bundle.Manifest.Status == statusRunning || bundle.Manifest.Status == statusUnknown
	finishedStatic := r.stage != nil && bundle.Manifest.FinishedAt != nil
	if pending || bundle.Manifest.Entries[engine.EntryResult].Sha256 != "" || finishedStatic {
		bundle.Manifest.Status = statusUnknown
		if err := bundle.SaveManifestContext(ctx); err != nil {
			return nil, err
		}
		return nil, engine.ErrMissingRunState
	}
	return nil, nil
}

func recoverExecutionArchive(ctx context.Context, bundle *engine.BundleStore, plan engine.Plan, executionDir string) (
	*engine.BundleArchive, error,
) {
	resume, err := bundle.CanResumeContext(ctx, plan, executionDir)
	if err != nil || resume {
		return nil, err
	}
	archive, err := bundle.ExportArchive(plan, executionDir)
	if err != nil {
		return nil, err
	}
	return &archive, nil
}

func (r bundleReview) executePlan(ctx context.Context, plan engine.Plan, cfg config.Config, fail bundleFailure) int {
	bundle := r.bundle
	executionDir := filepath.Join(bundle.Directory, bundleExecutionDir)
	archive, err := r.recoverArchive(ctx, plan, executionDir)
	if err != nil {
		return fail(phaseRecovery, err)
	}
	if archive != nil {
		return r.finish(ctx, bundle, *archive, r.stage, &plan)
	}
	var result engine.Result
	if err = ctx.Err(); err != nil {
		return fail(phaseCheckpoint, err)
	}
	if r.stage != nil && bundle.Manifest.FinishedAt != nil {
		return fail(phaseRecovery, errors.New("completed bundle cannot resume inference"))
	}
	bundle.Manifest.Status = statusRunning
	if err = bundle.SaveManifestContext(ctx); err != nil {
		return fail(phaseCheckpoint, err)
	}
	var runErr error
	err = r.phase(phaseRun, func() error { result, runErr = engine.Run(ctx, plan, cfg, executionDir); return runErr })
	if result.Kind == "" {
		if err == nil {
			err = errors.New("review returned no native result")
		}
		return fail(phaseRun, err)
	}
	finishedAt := time.Now().UTC()
	bundle.Manifest.FinishedAt = &finishedAt
	if err = bundle.SaveResult(result, r.stage); err != nil {
		return fail(phaseResult, err)
	}
	finished, err := bundle.ExportArchive(plan, executionDir)
	if err != nil {
		return fail(phaseArchive, err)
	}
	if err = ctx.Err(); err != nil {
		return fail(phaseRun, err)
	}
	return r.finish(ctx, bundle, finished, r.stage, &plan)
}
