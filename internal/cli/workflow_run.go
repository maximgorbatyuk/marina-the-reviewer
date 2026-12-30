package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func (w nativeWorkflow) runSavedPlan(ctx context.Context) int {
	a := &w.args
	p, e := readSavedPlan(a.input, w.read)
	if e != nil {
		return w.fail(e, 5)
	}
	if a.runDir == "" {
		a.runDir = filepath.Join(defaultRunDirectory, p.RunID)
	}
	if err := validateReviewOutputPaths(commandRun, *a); err != nil {
		return w.fail(err, 2)
	}
	if err := validateRouteOutputPaths(p.Route, config.Config{}, *a); err != nil {
		return w.fail(err, 2)
	}
	if code := w.validateSavedStaticStage(ctx, p); code != 0 {
		return code
	}
	return w.runSavedPlanWithConfig(ctx, p)
}

func (w nativeWorkflow) validateSavedStaticStage(ctx context.Context, p engine.Plan) int {
	if e := p.ValidateStaticStageContext(ctx); e != nil {
		if cancelled := contextExit(ctx, w.errOut); cancelled != 0 {
			return cancelled
		}
		return w.fail(e, 5)
	}
	if p.Static != nil {
		if w.args.format != formatNative {
			return w.fail(errors.New("saved static analysis requires the native output format"), 2)
		}
		if _, err := staticWorkingDirectory(w.args); err != nil {
			return w.fail(err, 2)
		}
	}
	return 0
}

func (w nativeWorkflow) runSavedPlanWithConfig(ctx context.Context, p engine.Plan) int {
	a := w.args
	failConfiguration := func(err error) int {
		if p.Static != nil {
			return failAfterStatic(ctx, p.Static, nil, reasonProviderConfigurationFailed, err, 2, a, w.out, w.errOut)
		}
		return w.fail(err, 2)
	}
	cfg, e := loadConfig(a.config)
	if e != nil {
		return failConfiguration(e)
	}
	if err := validateRouteOutputPaths(p.Route, cfg, a); err != nil {
		return w.fail(err, 2)
	}
	if err := applyRunCredential(a, cfg, &p.Route); err != nil {
		return failConfiguration(err)
	}
	return w.runPlan(ctx, p, cfg, nil)
}

func readSavedPlan(path string, read workflowInput) (engine.Plan, error) {
	raw, err := read(path)
	if err != nil {
		return engine.Plan{}, err
	}
	var plan engine.Plan
	if json.Unmarshal(raw, &plan) != nil {
		return engine.Plan{}, errors.New("invalid plan JSON")
	}
	if _, err := review.FindingID(plan.RunID, plan.PassID, ""); err != nil {
		return engine.Plan{}, errors.New("invalid plan identity")
	}
	return plan, nil
}

func (w nativeWorkflow) runPlan(ctx context.Context, p engine.Plan, c config.Config,
	reportSource *htmlReviewSource) int {
	if w.args.runDir == "" {
		w.args.runDir = filepath.Join(defaultRunDirectory, p.RunID)
	}
	if code := w.preparePlanExecution(ctx, p, c, reportSource); code != 0 {
		return code
	}
	var result engine.Result
	var details engine.RunDetails
	var err error
	if reportSource != nil {
		result, details, err = engine.RunWithDetails(ctx, p, c, w.args.runDir)
		details.StartedAt = reportSource.startedAt
	} else {
		result, err = engine.Run(ctx, p, c, w.args.runDir)
	}
	publication := planPublication{args: w.args, stage: p.Static, reportSource: reportSource, out: w.out, errOut: w.errOut}
	if result.Kind == "" {
		return publication.reportRunFailure(ctx, err)
	}
	return publication.finish(ctx, result, details, err)
}

const (
	defaultRunDirectory = "review-run"
	runDirectoryError   = "run directory could not be created"
)

func (w nativeWorkflow) preparePlanExecution(ctx context.Context, p engine.Plan, c config.Config,
	reportSource *htmlReviewSource,
) int {
	a, out, errOut := w.args, w.out, w.errOut
	if err := validateReviewOutputPaths(commandRun, a); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return 2
	}
	if err := validateRouteOutputPaths(p.Route, c, a); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return 2
	}
	if p.Static != nil && ctx.Err() != nil {
		return failAfterStatic(ctx, p.Static, reportSource, statusCanceled, ctx.Err(), 130, a, out, errOut)
	}
	if cancelled := contextExit(ctx, errOut); cancelled != 0 {
		return cancelled
	}
	if err := validateArchivePaths(commandRun, a); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return 2
	}
	if err := os.MkdirAll(filepath.Dir(a.runDir), 0700); err != nil {
		if p.Static != nil {
			return failAfterStatic(ctx, p.Static, reportSource, "run_directory_failed",
				errors.New(runDirectoryError), 5, a, out, errOut)
		}
		_, _ = fmt.Fprintln(errOut, runDirectoryError)
		return 5
	}
	return 0
}

type planPublication struct {
	args         arguments
	stage        *engine.StaticStage
	reportSource *htmlReviewSource
	out, errOut  io.Writer
}

func (publication planPublication) reportRunFailure(ctx context.Context, err error) int {
	var configurationError *engine.ConfigurationError
	if publication.stage != nil {
		code := 5
		reason := "execution_failed"
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			code, reason = 124, statusDeadlineExceeded
		case errors.As(err, &configurationError):
			code, reason = 2, reasonProviderConfigurationFailed
		case errors.Is(err, engine.ErrMissingRunState):
			reason = reasonRequestOutcomeUnknown
		}
		if err == nil {
			err = errors.New("review returned no native AI result")
		}
		return failAfterStatic(ctx, publication.stage, publication.reportSource, reason, err, code,
			publication.args, publication.out, publication.errOut)
	}
	if cancelled := contextExit(ctx, publication.errOut); cancelled != 0 {
		return cancelled
	}
	_, _ = fmt.Fprintln(publication.errOut, err)
	if errors.As(err, &configurationError) {
		return 2
	}
	return 5
}

func (publication planPublication) finish(ctx context.Context, result engine.Result, details engine.RunDetails,
	runErr error,
) int {
	if code := publication.writeResult(ctx, result, runErr); code != 0 {
		return code
	}
	stage, reportSource, errOut := publication.stage, publication.reportSource, publication.errOut
	if stage != nil {
		if reportSource != nil {
			if code := showReviewHTML(ctx, reportSource.snapshot, result, details, stage, errOut); code != 0 {
				return code
			}
		}
		if code := contextExit(ctx, errOut); code != 0 {
			return code
		}
	}
	if code := writePlanArtifacts(publication.args, errOut); code != 0 {
		return code
	}
	if cancelled := contextExit(ctx, errOut); cancelled != 0 {
		return cancelled
	}
	if reportSource != nil && stage == nil && hasHTMLReview(result.Status) {
		if code := showReviewHTML(ctx, reportSource.snapshot, result, details, nil, errOut); code != 0 {
			return code
		}
	}
	return planResultExit(stage, result, runErr, publication.args.failOn, errOut)
}

func (publication planPublication) writeResult(ctx context.Context, result engine.Result, runErr error) int {
	if publication.stage == nil {
		var wire any = result
		if publication.args.format == formatMarinaV3 {
			wire = result.Result
		}
		return outputValue(wire, publication.args.output, publication.out, publication.errOut)
	}
	reason := "review_completed"
	switch {
	case errors.Is(runErr, context.DeadlineExceeded):
		reason = statusDeadlineExceeded
	case errors.Is(runErr, engine.ErrUnknownRequestOutcome):
		reason = reasonRequestOutcomeUnknown
	case runErr != nil:
		reason = "provider_review_incomplete"
	}
	return writeCombinedReview(ctx, publication.stage, &result, reason,
		publication.args, publication.out, publication.errOut)
}

func writePlanArtifacts(a arguments, errOut io.Writer) int {
	if a.archiveOutput != "" {
		archive, archiveErr := engine.ExportArchive(a.runDir)
		if archiveErr == nil {
			archiveErr = archive.Write(a.archiveOutput)
		}
		if archiveErr != nil {
			_, _ = fmt.Fprintln(errOut, "execution archive could not be written:", archiveErr)
			return 5
		}
	}
	if a.eventsFile != "" {
		data, e := runstore.ReadPrivate(filepath.Join(a.runDir, runEventsFile), runstore.MaximumDocumentBytes)
		if errors.Is(e, os.ErrNotExist) {
			data = nil
			e = nil
		}
		if e == nil {
			e = writeEvents(a.eventsFile, data)
		}
		if e != nil {
			_, _ = fmt.Fprintln(errOut, "events could not be written")
			return 5
		}
	}
	return 0
}

func planResultExit(stage *engine.StaticStage, result engine.Result, runErr error, failOn string,
	errOut io.Writer,
) int {
	if runErr != nil {
		_, _ = fmt.Fprintln(errOut, runErr)
		if stage != nil && errors.Is(runErr, context.DeadlineExceeded) {
			return 124
		}
		if result.Status == statusFailed {
			return 4
		}
		return 3
	}
	if stage != nil {
		if stage.Report.Status == staticanalysis.Partial {
			return 3
		}
		if stage.Report.MeetsSeverity(staticanalysis.Severity(failOn)) {
			return 10
		}
	}
	threshold := map[staticanalysis.Severity]int{
		staticanalysis.Warning: 1, staticanalysis.Error: 2, staticanalysis.Critical: 3,
	}[staticanalysis.Severity(failOn)]
	if threshold == 0 {
		return 0
	}
	for _, f := range result.Result.Findings {
		if f.Severity >= threshold {
			return 10
		}
	}
	return 0
}
