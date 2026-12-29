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

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func staticWorkingDirectory(a arguments) (string, error) {
	if a.format != "native" {
		return "", errors.New("--mode static requires the native output format")
	}
	if a.artifactsDir != "" || a.runDir != "" || a.archiveOutput != "" || a.eventsFile != "" || a.withUI {
		return "", errors.New("--mode static currently supports a local JSON report; use --output to save it")
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", errors.New("could not determine the working directory for static analysis")
	}
	if a.output != "" && a.output != "-" {
		config := filepath.Join(cwd, ".marinadoreview", "config.toml")
		if sameStaticOutputPath(a.output, config) {
			return "", errors.New("static report output conflicts with .marinadoreview/config.toml")
		}
	}
	return cwd, nil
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

func executeStatic(ctx context.Context, snapshot review.Snapshot, cwd string, a arguments, out, errOut io.Writer) int {
	result, err := engine.RunStatic(ctx, snapshot, cwd)
	if cancelled := contextExit(ctx, errOut); cancelled != 0 {
		return cancelled
	}
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		if errors.Is(err, engine.ErrStaticConfiguration) {
			return 2
		}
		return 5
	}
	if code := writeStaticReport(ctx, result, a.output, out, errOut, runstore.MaximumDocumentBytes); code != 0 {
		return code
	}
	if result.Status == staticanalysis.Partial {
		return 3
	}
	if result.MeetsSeverity(staticanalysis.Severity(a.failOn)) {
		return 10
	}
	return 0
}

func writeStaticReport(ctx context.Context, result staticanalysis.Result, path string, out, errOut io.Writer, maximum int) int {
	if cancelled := contextExit(ctx, errOut); cancelled != 0 {
		return cancelled
	}
	var err error
	if path != "" && path != "-" {
		err = runstore.AtomicJSONLimitContext(ctx, path, result, maximum)
	} else {
		// Validate the complete JSON size before publishing any part of the report.
		var report bytes.Buffer
		encoder := json.NewEncoder(&report)
		encoder.SetEscapeHTML(false)
		err = encoder.Encode(result)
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
