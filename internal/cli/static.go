package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/reviewoutput"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func reviewMode(command string, a arguments) (engine.ReviewMode, error) {
	mode := engine.ReviewMode(a.mode)
	if mode == "" {
		mode = engine.ModeAI
		if command == commandReview {
			mode = engine.ModeAll
		}
	}
	if mode != engine.ModeAI && mode != engine.ModeAll && mode != engine.ModeStatic {
		return "", errors.New("--mode must be ai, all or static")
	}
	if mode == engine.ModeStatic && command != "review" {
		return "", errors.New("--mode static requires review")
	}
	if a.stopBeforeAI != "" && (mode != engine.ModeAll || a.stopBeforeAI != "warning" && a.stopBeforeAI != "error" && a.stopBeforeAI != "critical") {
		return "", errors.New("--stop-before-ai-on requires all mode and a severity of warning, error or critical")
	}
	return mode, nil
}

func staticWorkingDirectory(a arguments) (string, error) {
	if a.mode == string(engine.ModeStatic) && (a.runDir != "" || a.archiveOutput != "" || a.eventsFile != "") {
		return "", errors.New("--mode static reports local results with --output or --artifacts-dir")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", errors.New("could not determine the working directory for static analysis")
	}
	if err := guardStaticOutput(cwd, a.output, a.archiveOutput, a.eventsFile); err != nil {
		return "", err
	}
	return cwd, nil
}

func guardStaticOutput(cwd string, paths ...string) error {
	config := filepath.Join(cwd, ".marinadoreview", "config.toml")
	for _, path := range paths {
		if err := requireSeparatePath(streamPath(path), config); err != nil {
			return errors.New("static report output conflicts with .marinadoreview/config.toml")
		}
	}
	return nil
}

func finishLocalReview(ctx context.Context, snapshot review.Snapshot, stage *engine.StaticStage, startedAt time.Time, a arguments, out, errOut io.Writer) int {
	var code int
	if stage.Mode == engine.ModeAll {
		code = writeAllReview(ctx, stage, nil, nil, stage.Decision, a, out, errOut)
	} else {
		code = publishNativeResult(ctx, string(stage.Report.Status), "", stage, nil, nil, a, out, errOut)
	}
	if code != 0 {
		return code
	}
	if code := contextExit(ctx, errOut); code != 0 {
		return code
	}
	if a.withUI {
		if code := showReviewHTML(ctx, snapshot, engine.Result{}, engine.RunDetails{StartedAt: startedAt}, stage, errOut); code != 0 {
			return code
		}
	}
	if stage.Report.Status == staticanalysis.Partial {
		return 3
	}
	if stage.Decision == engine.AIStopped || stage.Report.MeetsSeverity(staticanalysis.Severity(a.failOn)) {
		return 10
	}
	return 0
}

func publishNativeResult(ctx context.Context, status, reason string, stage *engine.StaticStage, ai *engine.Result, plan *engine.Plan,
	a arguments, out, errOut io.Writer,
) int {
	result := reviewoutput.New(status, reason, stage, ai, plan)
	return writeReviewReport(ctx, result, a.output, out, errOut, runstore.MaximumDocumentBytes)
}

func writeReviewReport(ctx context.Context, value any, path string, out, errOut io.Writer, maximum int) int {
	if cancelled := contextExit(ctx, errOut); cancelled != 0 {
		return cancelled
	}
	var err error
	if path != "" && path != "-" {
		err = runstore.AtomicJSONLimitContext(ctx, path, value, maximum)
	} else {
		// Validate the complete JSON size before publishing any part of the report.
		var report bytes.Buffer
		encoder := json.NewEncoder(&report)
		encoder.SetEscapeHTML(false)
		err = encoder.Encode(value)
		if err == nil && report.Len() > maximum {
			err = &runstore.ArtifactSizeError{Artifact: "stdout", Actual: int64(report.Len()), Allowed: int64(maximum)}
		}
		if err == nil && ctx.Err() == nil {
			_, err = report.WriteTo(out)
		}
	}
	if cancelled := contextExit(ctx, errOut); cancelled != 0 {
		return cancelled
	}
	if err != nil {
		_, _ = fmt.Fprintln(errOut, "output could not be written:", err)
		return 5
	}
	return 0
}

func writeAllReview(ctx context.Context, stage *engine.StaticStage, ai *engine.Result, plan *engine.Plan, reason string, a arguments, out, errOut io.Writer) int {
	cancellation := ctx.Err()
	if errors.Is(cancellation, context.DeadlineExceeded) {
		reason = "deadline_exceeded"
	} else if errors.Is(cancellation, context.Canceled) {
		reason = "canceled"
	}
	executionStatus := ""
	if ai != nil {
		executionStatus = ai.Status
	}
	status := engine.ReviewStatus(stage, executionStatus, reason)
	// Cancellation during publication must leave the completed local report available.
	return publishNativeResult(context.WithoutCancel(ctx), status, reason, stage, ai, plan, a, out, errOut)
}

func failAfterStatic(ctx context.Context, stage *engine.StaticStage, report *htmlReviewSource, reason string, failure error, exitCode int, a arguments, out, errOut io.Writer) int {
	_, _ = fmt.Fprintln(errOut, failure)
	if code := writeAllReview(ctx, stage, nil, nil, reason, a, out, errOut); code != 0 {
		return code
	}
	if report != nil {
		if code := showReviewHTML(ctx, report.snapshot, engine.Result{}, engine.RunDetails{StartedAt: report.startedAt}, stage, errOut); code != 0 {
			return code
		}
	}
	if code := contextExit(ctx, errOut); code != 0 {
		return code
	}
	return exitCode
}
