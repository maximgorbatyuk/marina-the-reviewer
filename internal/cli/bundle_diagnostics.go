package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"syscall"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

func reportBundleFailure(ctx context.Context, localBundle *engine.BundleStore, phase string, err error,
	output bundleOutput) int {
	diagnostic, code, status := bundleFailureDiagnostic(ctx, phase, err)
	_ = json.NewEncoder(output.errOut).Encode(diagnostic)
	if localBundle == nil {
		return code
	}
	// The reference stays available even when planning or provider execution fails.
	outputCode := output.writeReference(localBundle.Manifest, status)
	if manifestCode := outputValue(localBundle.Manifest, stdioPath, output.out, output.errOut); manifestCode != 0 {
		outputCode = manifestCode
	}
	if outputCode != 0 && code != 124 && code != 130 {
		code = outputCode
	}
	if output.args.withUI {
		showBundleFailureHTML(ctx, localBundle, output.errOut)
	}
	return code
}

func showBundleFailureHTML(ctx context.Context, bundle *engine.BundleStore, errOut io.Writer) {
	reportCtx := context.WithoutCancel(ctx)
	stage, err := bundle.StaticStageContext(reportCtx)
	if err != nil || stage == nil {
		return
	}
	snapshot, err := bundle.SnapshotContext(reportCtx)
	if err == nil {
		details := engine.RunDetails{StartedAt: bundle.Manifest.StartedAt}
		_ = showReviewHTML(ctx, snapshot.Snapshot, engine.Result{}, details, stage, errOut)
	}
}

func bundleFailureDiagnostic(ctx context.Context, phase string, err error) (map[string]any, int, string) {
	diagnostic := map[string]any{jsonPhase: phase, jsonStatus: statusFailed, "message": err.Error()}
	code, status := 5, statusFailed
	var resource *runstore.ContentLimitError
	var artifact *runstore.ArtifactSizeError
	if errors.As(err, &resource) {
		diagnostic[jsonDiagnosticCode] = "REVIEW_BUNDLE_RESOURCE_LIMIT"
		diagnostic["resource"] = resource.Resource
		diagnostic[jsonActual] = resource.Actual
		diagnostic[jsonAllowed] = resource.Allowed
	}
	if errors.As(err, &artifact) {
		diagnostic[jsonDiagnosticCode] = "REVIEW_ARTIFACT_SIZE_LIMIT"
		diagnostic["artifact"] = artifact.Artifact
		diagnostic[jsonActual] = artifact.Actual
		diagnostic[jsonAllowed] = artifact.Allowed
	}
	var configuration *engine.ConfigurationError
	if phase == phaseArguments || errors.Is(err, engine.ErrStaticConfiguration) ||
		errors.Is(err, runstore.ErrSharedWriterLock) || errors.As(err, &configuration) {
		code = 2
	}
	if errors.Is(err, engine.ErrMissingRunState) {
		status = statusUnknown
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		code, status = 124, statusDeadlineExceeded
		diagnostic[jsonDiagnosticCode] = "REVIEW_DEADLINE_EXCEEDED"
	} else if errors.Is(ctx.Err(), context.Canceled) || errors.Is(err, context.Canceled) {
		code, status = 130, statusCanceled
		diagnostic[jsonDiagnosticCode] = "REVIEW_CANCELLED"
	}
	return diagnostic, code, status
}

func bundlePhase(ctx context.Context, errOut io.Writer) func(string, func() error) error {
	started := time.Now()
	return func(name string, operation func() error) error {
		at := time.Now()
		before := cpuMilliseconds()
		_ = json.NewEncoder(errOut).Encode(map[string]any{jsonPhase: name, jsonStatus: statusStarted, "startedAt": at.UTC()})
		err := ctx.Err()
		if err == nil {
			err = operation()
		}
		if err == nil {
			err = ctx.Err()
		}
		status := statusCompleted
		if err != nil {
			status = statusFailed
		}
		_ = json.NewEncoder(errOut).Encode(map[string]any{
			jsonPhase: name, jsonStatus: status,
			"elapsedMilliseconds":      time.Since(at).Milliseconds(),
			"cpuMilliseconds":          cpuMilliseconds() - before,
			"totalElapsedMilliseconds": time.Since(started).Milliseconds(),
		})
		return err
	}
}

func cpuMilliseconds() int64 {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return 0
	}
	return usage.Utime.Sec*1000 + int64(usage.Utime.Usec)/1000 + usage.Stime.Sec*1000 + int64(usage.Stime.Usec)/1000
}

const (
	kindReviewResultReference       = "ReviewResultReference"
	bundleHTMLReadError             = "HTML report inputs could not be read:"
	bundleOutputProtected           = "bundle output aliases protected input or state"
	bundleStoredCredentialsRequired = "bundle review requires stored credential references"
	statusStarted                   = "started"
	statusCompleted                 = "completed"
	statusPrepared                  = "prepared"
	statusRunning                   = "running"
	statusUnknown                   = "unknown"
	jsonActual                      = "actual"
	jsonAllowed                     = "allowed"
	jsonDiagnosticCode              = "code"
	jsonKind                        = "kind"
	jsonPhase                       = "phase"
	jsonStatus                      = "status"
	jsonRunID                       = "runId"
	jsonPassID                      = "passId"
	jsonStaticRef                   = "staticRef"
	bundleAIInvocationFile          = "ai-invocation.json"
	bundleInvocationFile            = "invocation.json"
	bundleExecutionDir              = "execution"
	bundleContentDir                = "content"
	bundleManifestFile              = engine.BundleManifestFile
	phaseStart                      = "start"
	phaseConfiguration              = "configuration"
	phaseArguments                  = "arguments"
	phaseCheckpoint                 = "checkpoint"
	phaseAnalysis                   = "analysis"
	phaseAnalysisResume             = "analysis-resume"
	phaseIdentity                   = "identity"
	phaseRecovery                   = "recovery"
	phaseResume                     = "resume"
	phaseStaticResume               = "static-resume"
	phaseLease                      = "lease"
	phaseExport                     = "export"
	phaseArchive                    = "archive"
	phasePlan                       = "plan"
	phaseResult                     = "result"
	phaseSnapshot                   = "snapshot"
	phaseStatic                     = "static"
	phasePrepare                    = "prepare"
	phaseRun                        = "run"
)
