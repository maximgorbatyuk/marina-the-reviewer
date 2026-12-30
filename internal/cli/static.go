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
	"strings"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func reviewMode(command string, a arguments) (engine.ReviewMode, error) {
	mode := engine.ReviewMode(a.mode)
	if mode == "" {
		mode = engine.ModeAI
		if command == "review" && a.format == "native" {
			mode = engine.ModeAll
		}
	}
	if mode != engine.ModeAI && mode != engine.ModeAll && mode != engine.ModeStatic {
		return "", errors.New("--mode must be ai, all or static")
	}
	if mode == engine.ModeStatic && command != "review" {
		return "", errors.New("--mode static requires review")
	}
	if mode != engine.ModeAI && a.format != "native" {
		return "", errors.New("static analysis requires the native output format")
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
		if path != "" && path != "-" && sameStaticOutputPath(path, config) {
			return errors.New("static report output conflicts with .marinadoreview/config.toml")
		}
	}
	return nil
}

func sameStaticOutputPath(a, b string) bool {
	// Preserve parent traversal because the writer uses the raw destination.
	left, leftName := filepath.Split(a)
	right, rightName := filepath.Split(b)
	if !strings.EqualFold(leftName, rightName) {
		return false
	}
	if sameStaticDirectory(left, right) {
		return true
	}
	// Reserve the settings name on case-insensitive filesystems even before its directory exists.
	leftParent, leftName := filepath.Split(strings.TrimRight(left, string(os.PathSeparator)))
	rightParent, rightName := filepath.Split(strings.TrimRight(right, string(os.PathSeparator)))
	return strings.EqualFold(leftName, rightName) && sameStaticDirectory(leftParent, rightParent)
}

func sameStaticDirectory(a, b string) bool {
	if a == "" {
		a = "."
	}
	if b == "" {
		b = "."
	}
	if a == b {
		return true
	}
	left, leftErr := os.Stat(a)
	right, rightErr := os.Stat(b)
	return leftErr == nil && rightErr == nil && left.IsDir() && right.IsDir() && os.SameFile(left, right)
}

func finishLocalReview(ctx context.Context, snapshot review.Snapshot, stage *engine.StaticStage, startedAt time.Time, a arguments, out, errOut io.Writer) int {
	var code int
	if stage.Mode == engine.ModeAll {
		code = writeCombinedReview(ctx, stage, nil, stage.Decision, a, out, errOut)
	} else {
		code = writeStaticReport(ctx, stage.Report, a.output, out, errOut, runstore.MaximumDocumentBytes)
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

func writeStaticReport(ctx context.Context, result staticanalysis.Result, path string, out, errOut io.Writer, maximum int) int {
	return writeReviewReport(ctx, result, path, out, errOut, maximum)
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

func combinedReview(stage *engine.StaticStage, ai *engine.Result, reason string) engine.CombinedResult {
	status := "failed"
	switch {
	case reason == "canceled" || reason == "deadline_exceeded":
		status = reason
	case reason == engine.AIStopped && stage.Report.Status == staticanalysis.Partial:
		status = "partial"
	case reason == engine.AIStopped:
		status = "stopped"
	case ai != nil:
		status = ai.Status
		if status == "complete" && stage.Report.Status == staticanalysis.Partial {
			status = "partial"
		}
	}
	return engine.CombinedResult{SchemaVersion: 1, Kind: "CombinedReviewResult", Status: status, Static: stage.Report, AI: ai, AIReason: reason}
}

func writeCombinedReview(ctx context.Context, stage *engine.StaticStage, ai *engine.Result, reason string, a arguments, out, errOut io.Writer) int {
	cancellation := ctx.Err()
	if errors.Is(cancellation, context.DeadlineExceeded) {
		reason = "deadline_exceeded"
	} else if errors.Is(cancellation, context.Canceled) {
		reason = "canceled"
	}
	// Cancellation during publication must leave the completed local report available.
	return writeReviewReport(context.WithoutCancel(ctx), combinedReview(stage, ai, reason), a.output, out, errOut, runstore.MaximumDocumentBytes)
}

func failAfterStatic(ctx context.Context, stage *engine.StaticStage, report *htmlReviewSource, reason string, failure error, exitCode int, a arguments, out, errOut io.Writer) int {
	if code := writeCombinedReview(ctx, stage, nil, reason, a, out, errOut); code != 0 {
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
	_, _ = fmt.Fprintln(errOut, failure)
	return exitCode
}
