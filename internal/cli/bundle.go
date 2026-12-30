package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func executeBundle(ctx context.Context, command string, a arguments, in io.Reader, out, errOut io.Writer) int {
	var localBundle *engine.BundleStore
	fail := func(phase string, err error) int {
		diagnostic := map[string]any{"phase": phase, "status": "failed", "message": err.Error()}
		code, status := 5, "failed"
		var resource *runstore.ContentLimitError
		var artifact *runstore.ArtifactSizeError
		if errors.As(err, &resource) {
			diagnostic["code"] = "REVIEW_BUNDLE_RESOURCE_LIMIT"
			diagnostic["resource"] = resource.Resource
			diagnostic["actual"] = resource.Actual
			diagnostic["allowed"] = resource.Allowed
		}
		if errors.As(err, &artifact) {
			diagnostic["code"] = "REVIEW_ARTIFACT_SIZE_LIMIT"
			diagnostic["artifact"] = artifact.Artifact
			diagnostic["actual"] = artifact.Actual
			diagnostic["allowed"] = artifact.Allowed
		}
		if errors.Is(err, engine.ErrStaticConfiguration) {
			code = 2
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			code, status = 124, "deadline_exceeded"
			diagnostic["code"] = "REVIEW_DEADLINE_EXCEEDED"
		} else if errors.Is(ctx.Err(), context.Canceled) {
			code, status = 130, "canceled"
			diagnostic["code"] = "REVIEW_CANCELLED"
		}
		_ = json.NewEncoder(errOut).Encode(diagnostic)
		if localBundle != nil {
			// The reference stays available even when planning or provider execution fails.
			_ = writeBundleResultReference(localBundle.Manifest, status, a, out, errOut)
			_ = outputValue(localBundle.Manifest, "-", out, errOut)
			if a.withUI {
				reportCtx := context.WithoutCancel(ctx)
				stage, e := localBundle.StaticStageContext(reportCtx)
				if e == nil && stage != nil {
					if snapshot, e := localBundle.SnapshotContext(reportCtx); e == nil {
						_ = showReviewHTML(ctx, snapshot.Snapshot, engine.Result{}, engine.RunDetails{StartedAt: localBundle.Manifest.StartedAt}, stage, errOut)
					}
				}
			}
		}
		return code
	}
	if err := ctx.Err(); err != nil {
		return fail("start", err)
	}
	if command != "review" && command != "archive" {
		return fail("arguments", errors.New("--artifacts-dir requires review or archive"))
	}
	if a.exportDir != "" && command != "archive" {
		return fail("arguments", errors.New("--export-dir requires archive --artifacts-dir"))
	}
	if a.runDir != "" || a.format != "native" || a.eventsFile != "" || a.input != "" {
		return fail("arguments", errors.New("bundle review fixes its native run directory and requires stored credential references"))
	}
	if a.apiKey != "" && (command == "archive" || a.mode == string(engine.ModeAI)) {
		return fail("arguments", errors.New("bundle review requires stored credential references"))
	}
	if a.archiveOutput == "-" {
		return fail("arguments", errors.New("bundle archive requires a private output file"))
	}
	if command == "archive" {
		return archiveBundle(ctx, a, out, errOut, fail)
	}
	if a.baseSHA == "" || a.startSHA == "" || a.headSHA == "" {
		return fail("arguments", errors.New("bundle review requires --base-sha, --start-sha and --head-sha"))
	}
	if a.failOn != "" {
		return fail("arguments", errors.New("bundle review reports findings independently of its execution status"))
	}
	if err := validateArchivePaths("review", a); err != nil {
		return fail("arguments", err)
	}
	policyLimits := engine.BundleResourcePolicy{MaximumUniqueBytes: a.maxBundleUniqueBytes, MaximumParts: a.maxBundleParts, MaximumPartBytes: runstore.MaximumContentPartBytes, DeadlineSeconds: a.deadlineSeconds}
	for _, path := range []string{a.output, a.archiveOutput} {
		if err := validateBundleOutput(a.artifactsDir, path); err != nil {
			return fail("arguments", err)
		}
	}
	bundle, err := engine.OpenBundleWithPolicy(a.artifactsDir, "", policyLimits)
	if err != nil {
		return fail("identity", err)
	}
	leaseKey := bundle.Manifest.InvocationSha256
	if leaseKey == "" {
		leaseKey = review.Hash("initial review bundle lease")
	}
	lease, err := runstore.Open(bundle.Directory, leaseKey)
	if err != nil {
		return fail("lease", err)
	}
	defer lease.Close()
	// Mode selection and all state changes must use the manifest observed under the lease.
	bundle, err = engine.OpenBundleWithPolicy(a.artifactsDir, "", policyLimits)
	if err != nil {
		return fail("identity", err)
	}
	if bundle.Manifest.ResourcePolicy != policyLimits || bundle.Manifest.BaseSha != "" &&
		(bundle.Manifest.BaseSha != a.baseSHA || bundle.Manifest.StartSha != a.startSHA || bundle.Manifest.HeadSha != a.headSHA) {
		return fail("identity", errors.New("saved source or resource policy does not match the pinned invocation"))
	}
	mode, err := bundleReviewMode(a.mode, bundle.Manifest)
	if err != nil {
		return fail("identity", err)
	}
	stop := staticanalysis.Severity(a.stopBeforeAI)
	if stop != "" && (mode != engine.ModeAll || stop != staticanalysis.Warning && stop != staticanalysis.Error && stop != staticanalysis.Critical) {
		return fail("arguments", errors.New("--stop-before-ai-on requires mode all and a warning, error or critical threshold"))
	}
	resumingStatic := mode != engine.ModeAI && bundle.Manifest.InvocationSha256 != ""
	repository, err := filepath.Abs(a.repo)
	if err == nil {
		if resumingStatic {
			repository, err = physicalArchivePath(repository)
		} else {
			repository, err = filepath.EvalSymlinks(repository)
		}
	}
	if err != nil {
		return fail("configuration", err)
	}
	deadline := bundle.Manifest.StartedAt.Add(time.Duration(bundle.Manifest.DeadlineSeconds) * time.Second)
	if !resumingStatic {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	phase := bundlePhase(ctx, errOut)
	var stage *engine.StaticStage
	if mode != engine.ModeAI {
		cwd, err := os.Getwd()
		if err != nil {
			return fail("configuration", err)
		}
		if err = guardStaticOutput(cwd, a.output, a.archiveOutput); err != nil {
			return fail("arguments", err)
		}
		if bundle.Manifest.InvocationSha256 != "" {
			if bundle.Manifest.RepositorySHA256 != review.Hash(repository) {
				return fail("identity", errors.New("saved bundle belongs to a different source repository"))
			}
			err = phase("static-resume", func() error { var e error; stage, e = bundle.StaticStageContext(ctx); return e })
			if err != nil {
				return fail("static-resume", err)
			}
			if stage == nil || stage.Mode != mode || stop != "" && stage.StopBeforeAI != stop {
				return fail("identity", errors.New("saved static mode or stop threshold differs from the invocation"))
			}
		} else {
			if err = ensureNewBundle(bundle.Directory); err != nil {
				return fail("identity", err)
			}
			var source review.Snapshot
			if err = phase("prepare", func() error {
				var e error
				source, e = review.Prepare(ctx, review.PrepareOptions{Repository: repository, Base: a.baseSHA, Start: a.startSHA, Head: a.headSHA, ExactBase: true})
				return e
			}); err != nil {
				return fail("prepare", err)
			}
			if err = phase("static", func() error {
				var e error
				stage, e = engine.ResolveStaticStage(ctx, source, cwd, mode, stop, nil)
				if e != nil {
					return e
				}
				if e = bundle.SaveStaticStageContext(ctx, engine.WrapSnapshot(source, nil), stage, repository); e != nil {
					return e
				}
				localBundle = bundle
				return nil
			}); err != nil {
				return fail("static", err)
			}
		}
		localBundle = bundle
		if resumingStatic && bundle.Manifest.FinishedAt == nil {
			// Verify the saved report even when the deadline has already ended work.
			var cancel context.CancelFunc
			ctx, cancel = context.WithDeadline(ctx, deadline)
			defer cancel()
			phase = bundlePhase(ctx, errOut)
		}
		if !stage.AIAllowed() {
			archive, err := bundle.FinishStaticContext(ctx)
			if err != nil {
				return fail("archive", err)
			}
			return finishStaticBundle(ctx, bundle, archive, stage, a, out, errOut)
		}
		if err = ctx.Err(); err != nil {
			return fail("static-resume", err)
		}
		if bundle.Manifest.AIInvocationSHA256 == "" {
			if err = verifyUnstartedBundleAI(bundle); err != nil {
				return fail("identity", err)
			}
		}
		if bundle.Manifest.FinishedAt != nil && (bundle.Manifest.Entries["plan"].Sha256 == "" || bundle.Manifest.Entries["result"].Sha256 == "") {
			return fail("recovery", errors.New("completed bundle has no committed plan or result"))
		}
	}
	if a.apiKey != "" {
		return fail("arguments", errors.New("bundle review requires stored credential references"))
	}
	cfg, route, err := routing(a)
	if err != nil {
		return fail("configuration", err)
	}
	read := func(path string) (json.RawMessage, error) {
		if path == "-" {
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
		return fail("configuration", err)
	}
	var task json.RawMessage
	if a.taskFile != "" {
		task, err = read(a.taskFile)
		if err != nil || !json.Valid(task) {
			return fail("configuration", errors.New("task must be valid JSON"))
		}
	}
	fingerprint, err := json.Marshal(struct {
		Version        int                         `json:"version"`
		Repository     string                      `json:"repository"`
		BaseSha        string                      `json:"baseSha"`
		StartSha       string                      `json:"startSha"`
		HeadSha        string                      `json:"headSha"`
		PolicySha256   string                      `json:"policySha256"`
		TaskSha256     string                      `json:"taskSha256"`
		Route          any                         `json:"route"`
		ResourcePolicy engine.BundleResourcePolicy `json:"resourcePolicy"`
	}{2, repository, a.baseSHA, a.startSHA, a.headSHA, review.Hash(prompt), review.Hash(string(task)), route, policyLimits})
	if err != nil {
		return fail("configuration", err)
	}
	identity := review.Hash(string(fingerprint))
	inputName := "invocation.json"
	if stage == nil {
		if bundle.Manifest.InvocationSha256 != "" && bundle.Manifest.InvocationSha256 != identity {
			return fail("identity", errors.New("saved bundle belongs to a different invocation or resource policy"))
		}
		if bundle.Manifest.InvocationSha256 == "" {
			if err = ensureNewBundle(bundle.Directory); err != nil {
				return fail("identity", err)
			}
			bundle.Manifest.InvocationSha256 = identity
			bundle.Manifest.BaseSha, bundle.Manifest.StartSha, bundle.Manifest.HeadSha = a.baseSHA, a.startSHA, a.headSHA
			if err = bundle.SaveManifestContext(ctx); err != nil {
				return fail("identity", err)
			}
		}
	} else {
		inputName = "ai-invocation.json"
		saved := bundle.Manifest.AIInvocationSHA256
		if saved != "" && saved != identity {
			return fail("identity", errors.New("saved AI invocation differs from the selected provider inputs"))
		}
	}
	if err = commitBundleInvocation(ctx, filepath.Join(bundle.Directory, inputName), fingerprint); err != nil {
		return fail("identity", err)
	}
	if stage != nil && bundle.Manifest.AIInvocationSHA256 == "" {
		bundle.Manifest.AIInvocationSHA256 = identity
		if err = bundle.SaveManifestContext(ctx); err != nil {
			return fail("identity", err)
		}
	}
	if _, ok := bundle.Manifest.Entries["plan"]; ok {
		if _, source := bundle.Manifest.Entries["snapshot"]; !source {
			return fail("snapshot", errors.New("saved plan has no source snapshot"))
		}
	}
	var plan engine.Plan
	if _, ok := bundle.Manifest.Entries["plan"]; !ok {
		if _, err = bundle.RecoverPlanMetadataContext(ctx); err != nil {
			return fail("plan", err)
		}
	}
	if _, ok := bundle.Manifest.Entries["plan"]; ok {
		if err = phase("resume", func() error { var e error; plan, e = bundle.LoadPlanContext(ctx); return e }); err != nil {
			return fail("resume", err)
		}
	} else {
		if _, err = os.Lstat(filepath.Join(bundle.Directory, "execution")); err == nil {
			return fail("identity", errors.New("saved execution has no committed plan; it must not be rebuilt"))
		} else if !errors.Is(err, os.ErrNotExist) {
			return fail("identity", err)
		}
		var snapshot engine.Snapshot
		if _, ok := bundle.Manifest.Entries["snapshot"]; ok {
			if err = phase("snapshot", func() error { var e error; snapshot, e = bundle.SnapshotContext(ctx); return e }); err != nil {
				return fail("snapshot", err)
			}
		} else {
			err = phase("prepare", func() error {
				source, e := review.Prepare(ctx, review.PrepareOptions{Repository: repository, Base: a.baseSHA, Start: a.startSHA, Head: a.headSHA, ExactBase: true})
				if e != nil {
					return e
				}
				if e = ctx.Err(); e != nil {
					return e
				}
				snapshot = engine.WrapSnapshot(source, task)
				return bundle.SaveSnapshotContext(ctx, snapshot)
			})
			if err != nil {
				return fail("prepare", err)
			}
		}
		if stage != nil {
			snapshot.Task = task
		}
		var document review.Document
		if _, ok := bundle.Manifest.Entries["document"]; ok {
			err = phase("analysis-resume", func() error { saved, e := bundle.SharedDocumentContext(ctx); document = saved.Document; return e })
		} else {
			if bundle.Manifest.SelectionVersion < 1 || bundle.Manifest.SelectionVersion > review.CurrentSelectionVersion {
				return fail("analysis", errors.New("saved selection policy requires its original analyzer; a new policy must not rebuild this invocation"))
			}
			err = phase("analysis", func() error {
				var e error
				document, e = review.AnalyzeSelectionContext(ctx, snapshot.Snapshot, bundle.Manifest.SelectionVersion)
				return e
			})
		}
		if err != nil {
			return fail("analysis", err)
		}
		err = phase("plan", func() error {
			var e error
			plan, e = engine.BuildDocumentContext(ctx, document, route, prompt, snapshot.Task)
			if e != nil {
				return e
			}
			if e = ctx.Err(); e != nil {
				return e
			}
			plan.DeadlineSeconds = policyLimits.DeadlineSeconds
			plan.RunID, plan.PassID = bundle.Manifest.RunID, bundle.Manifest.PassID
			plan.AttachStaticStage(stage)
			return bundle.SavePlanContext(ctx, plan)
		})
		if err != nil {
			return fail("plan", err)
		}
		plan, err = bundle.LoadPlanContext(ctx)
		if err != nil {
			return fail("plan", err)
		}
	}
	if err = ctx.Err(); err != nil {
		return fail("plan", err)
	}
	plan.Route.RuntimeSecrets = route.RuntimeSecrets
	executionDir := filepath.Join(bundle.Directory, "execution")
	var result engine.Result
	if _, e := os.Lstat(filepath.Join(executionDir, "state.json")); e == nil {
		resume, e := bundle.CanResumeContext(ctx, plan, executionDir)
		if e != nil {
			return fail("recovery", e)
		}
		if !resume {
			archive, e := bundle.ExportArchive(plan, executionDir)
			if e != nil {
				return fail("recovery", e)
			}
			return finishBundle(ctx, bundle, archive, stage, a, out, errOut)
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return fail("recovery", e)
	} else if _, ok := bundle.Manifest.Entries["archive"]; ok {
		archive, e := bundle.PublicArchive(plan)
		if e != nil {
			return fail("recovery", e)
		}
		return finishBundle(ctx, bundle, archive, stage, a, out, errOut)
	} else if bundle.Manifest.Status == "running" || bundle.Manifest.Status == "unknown" || bundle.Manifest.Entries["result"].Sha256 != "" || stage != nil && bundle.Manifest.FinishedAt != nil {
		bundle.Manifest.Status = "unknown"
		if e = bundle.SaveManifestContext(ctx); e != nil {
			return fail("recovery", e)
		}
		return fail("recovery", errors.New("saved inference fence has no journal; its outcome is unknown and it must not be repeated"))
	}
	if err = ctx.Err(); err != nil {
		return fail("checkpoint", err)
	}
	if stage != nil && bundle.Manifest.FinishedAt != nil {
		return fail("recovery", errors.New("completed bundle cannot resume inference"))
	}
	bundle.Manifest.Status = "running"
	if err = bundle.SaveManifestContext(ctx); err != nil {
		return fail("checkpoint", err)
	}
	var runErr error
	err = phase("run", func() error { result, runErr = engine.Run(ctx, plan, cfg, executionDir); return runErr })
	if result.Kind == "" {
		if err == nil {
			err = errors.New("review returned no native result")
		}
		return fail("run", err)
	}
	finishedAt := time.Now().UTC()
	bundle.Manifest.FinishedAt = &finishedAt
	if err = bundle.SaveResult(result); err != nil {
		return fail("result", err)
	}
	archive, err := bundle.ExportArchive(plan, executionDir)
	if err != nil {
		return fail("archive", err)
	}
	if err = ctx.Err(); err != nil {
		return fail("run", err)
	}
	return finishBundle(ctx, bundle, archive, stage, a, out, errOut)
}

func bundleReviewMode(requested string, manifest engine.ArtifactBundle) (engine.ReviewMode, error) {
	_, hasStatic := manifest.Entries["static"]
	if manifest.Mode == "" && (hasStatic || manifest.StaticDigest != "" || manifest.RepositorySHA256 != "" || manifest.AIInvocationSHA256 != "") {
		return "", errors.New("saved static bundle mode is missing")
	}
	mode := engine.ReviewMode(requested)
	if mode == "" {
		if manifest.Mode != "" {
			mode = manifest.Mode
		} else if manifest.InvocationSha256 != "" {
			mode = engine.ModeAI
		} else {
			mode = engine.ModeAll
		}
	}
	if mode != engine.ModeAI && mode != engine.ModeStatic && mode != engine.ModeAll {
		return "", errors.New("bundle mode must be ai, all or static")
	}
	if manifest.InvocationSha256 != "" {
		stored := manifest.Mode
		if stored == "" {
			stored = engine.ModeAI
		}
		if mode != stored {
			return "", errors.New("saved bundle belongs to a different review mode")
		}
	}
	return mode, nil
}

func ensureNewBundle(directory string) error {
	for _, name := range []string{"plan.json", "invocation.json", "ai-invocation.json", "execution"} {
		if _, err := os.Lstat(filepath.Join(directory, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("saved bundle artifacts have no committed identity; they must not be rebuilt")
		}
	}
	return nil
}

func verifyUnstartedBundleAI(bundle *engine.BundleStore) error {
	m := bundle.Manifest
	invalid := errors.New("saved provider artifacts have no committed AI invocation")
	if m.Status != "prepared" || m.FinishedAt != nil || m.PlanHash != "" || m.PlanFileSha256 != "" {
		return invalid
	}
	for _, name := range []string{"plan", "result", "document", "archive"} {
		if _, exists := m.Entries[name]; exists {
			return invalid
		}
	}
	for _, name := range []string{"plan.json", "execution"} {
		if _, err := os.Lstat(filepath.Join(bundle.Directory, name)); !errors.Is(err, os.ErrNotExist) {
			return invalid
		}
	}
	return nil
}

func commitBundleInvocation(ctx context.Context, filename string, data []byte) error {
	saved, err := runstore.ReadPrivateContext(ctx, filename, runstore.MaximumDocumentBytes)
	if errors.Is(err, os.ErrNotExist) {
		return runstore.AtomicBytesContext(ctx, filename, data)
	}
	if err != nil {
		return err
	}
	if string(saved) != string(data) {
		return errors.New("saved invocation input changed")
	}
	return nil
}

func bundlePhase(ctx context.Context, errOut io.Writer) func(string, func() error) error {
	started := time.Now()
	return func(name string, operation func() error) error {
		at := time.Now()
		before := cpuMilliseconds()
		_ = json.NewEncoder(errOut).Encode(map[string]any{"phase": name, "status": "started", "startedAt": at.UTC()})
		err := ctx.Err()
		if err == nil {
			err = operation()
		}
		if err == nil {
			err = ctx.Err()
		}
		status := "completed"
		if err != nil {
			status = "failed"
		}
		_ = json.NewEncoder(errOut).Encode(map[string]any{"phase": name, "status": status, "elapsedMilliseconds": time.Since(at).Milliseconds(), "cpuMilliseconds": cpuMilliseconds() - before, "totalElapsedMilliseconds": time.Since(started).Milliseconds()})
		return err
	}
}

func archiveBundle(ctx context.Context, a arguments, out, errOut io.Writer, fail func(string, error) int) int {
	bundle, err := engine.OpenBundle(a.artifactsDir, "")
	if err != nil {
		return fail("archive", err)
	}
	identity := bundle.Manifest.InvocationSha256
	lease, err := runstore.Open(bundle.Directory, identity)
	if err != nil {
		return fail("archive", err)
	}
	defer lease.Close()
	// Exporting an existing bundle must retain resource limits chosen for its invocation.
	bundle, err = engine.OpenBundle(a.artifactsDir, "")
	if err != nil {
		return fail("archive", err)
	}
	if bundle.Manifest.InvocationSha256 != identity {
		return fail("archive", errors.New("saved bundle identity changed while opening its archive"))
	}
	for _, path := range []string{a.output, a.exportDir} {
		if err := validateBundleOutput(bundle.Directory, path); err != nil {
			return fail("archive", err)
		}
	}
	if a.output != "" && a.output != "-" && a.exportDir != "" {
		output, err := physicalArchivePath(a.output)
		if err != nil {
			return fail("archive", err)
		}
		destination, err := physicalArchivePath(a.exportDir)
		if err != nil {
			return fail("archive", err)
		}
		if withinDirectory(output, destination, archivePathsAlias) || withinDirectory(destination, output, archivePathsAlias) {
			return fail("archive", errors.New("archive output and export require separate destinations"))
		}
	}
	stage, err := bundle.StaticStageContext(ctx)
	if err != nil {
		return fail("archive", err)
	}
	if stage != nil {
		cwd, err := os.Getwd()
		if err != nil {
			return fail("archive", err)
		}
		if err := guardStaticOutput(cwd, a.output, a.exportDir); err != nil {
			return fail("archive", err)
		}
	}
	var archive any
	if stage != nil && !stage.AIAllowed() {
		archive, err = bundle.FinishStaticContext(ctx)
	} else {
		plan, planErr := bundle.LoadPlanContext(ctx)
		if planErr != nil {
			return fail("archive", planErr)
		}
		executionDir := filepath.Join(bundle.Directory, "execution")
		var result engine.BundleArchive
		if _, e := os.Lstat(filepath.Join(executionDir, "state.json")); errors.Is(e, os.ErrNotExist) {
			result, err = bundle.PublicArchive(plan)
		} else if e != nil {
			err = e
		} else {
			result, err = bundle.ExportArchive(plan, executionDir)
		}
		if err == nil {
			bundle.Manifest.Status = combinedBundleStatus(stage, result.Status)
			archive = result
		}
	}
	if err != nil {
		return fail("archive", err)
	}
	exporter := engine.Identity()
	bundle.Manifest.Exporter = &exporter
	if err = bundle.SaveManifestContext(ctx); err != nil {
		return fail("archive", err)
	}
	if a.output != "" && a.output != "-" {
		if err = runstore.AtomicJSONContext(ctx, a.output, archive); err != nil {
			return fail("archive", err)
		}
	}
	if a.exportDir != "" {
		if err = bundle.ExportPublic(a.exportDir); err != nil {
			return fail("export", err)
		}
	}
	if code := outputValue(bundle.Manifest, "-", out, errOut); code != 0 {
		return code
	}
	if stage != nil {
		return contextExit(ctx, errOut)
	}
	return 0
}

func finishStaticBundle(ctx context.Context, bundle *engine.BundleStore, archive engine.StaticBundleArchive, stage *engine.StaticStage, a arguments, out, errOut io.Writer) int {
	if a.output != "" && a.output != "-" {
		value := map[string]any{"schemaVersion": 2, "kind": "ReviewResultReference", "runId": archive.RunID, "passId": archive.PassID, "status": archive.Status, "staticRef": archive.StaticRef}
		if err := runstore.AtomicJSONContext(ctx, a.output, value); err != nil {
			if code := contextExit(ctx, errOut); code != 0 {
				return code
			}
			_, _ = fmt.Fprintln(errOut, err)
			return 5
		}
	}
	if a.archiveOutput != "" {
		if err := runstore.AtomicJSONContext(ctx, a.archiveOutput, archive); err != nil {
			if code := contextExit(ctx, errOut); code != 0 {
				return code
			}
			_, _ = fmt.Fprintln(errOut, err)
			return 5
		}
	}
	if code := outputValue(bundle.Manifest, "-", out, errOut); code != 0 {
		return code
	}
	if code := contextExit(ctx, errOut); code != 0 {
		return code
	}
	if a.withUI {
		snapshot, err := bundle.SnapshotContext(ctx)
		if err != nil {
			if code := contextExit(ctx, errOut); code != 0 {
				return code
			}
			_, _ = fmt.Fprintln(errOut, "HTML report inputs could not be read:", err)
			return 5
		}
		details := engine.RunDetails{StartedAt: archive.StartedAt, FinishedAt: archive.FinishedAt}
		if code := showReviewHTML(ctx, snapshot.Snapshot, engine.Result{}, details, stage, errOut); code != 0 {
			return code
		}
	}
	if stage.Report.Status == staticanalysis.Partial {
		return 3
	}
	if stage.Decision == engine.AIStopped {
		return 10
	}
	return 0
}

func combinedBundleStatus(stage *engine.StaticStage, aiStatus string) string {
	if stage != nil && stage.Report.Status == staticanalysis.Partial && aiStatus == "complete" {
		return "partial"
	}
	return aiStatus
}

func writeBundleResultReference(manifest engine.ArtifactBundle, status string, a arguments, out, errOut io.Writer) int {
	if a.output == "" || a.output == "-" {
		return 0
	}
	value := map[string]any{"schemaVersion": 2, "kind": "ReviewResultReference", "runId": manifest.RunID, "passId": manifest.PassID, "status": status}
	if ref, ok := manifest.Entries["result"]; ok {
		value["resultRef"] = ref
	}
	if ref, ok := manifest.Entries["static"]; ok {
		value["staticRef"] = ref
	}
	return outputValue(value, a.output, out, errOut)
}

func finishBundle(ctx context.Context, bundle *engine.BundleStore, archive engine.BundleArchive, stage *engine.StaticStage, a arguments, out, errOut io.Writer) int {
	reportCtx := ctx
	if stage != nil {
		reportCtx = context.WithoutCancel(ctx)
	}
	status := combinedBundleStatus(stage, archive.Status)
	if status != bundle.Manifest.Status {
		bundle.Manifest.Status = status
		if err := bundle.SaveManifestContext(reportCtx); err != nil {
			_, _ = fmt.Fprintln(errOut, err)
			return 5
		}
	}
	if code := writeBundleResultReference(bundle.Manifest, status, a, out, errOut); code != 0 {
		return code
	}
	if a.archiveOutput != "" {
		if err := runstore.AtomicJSON(a.archiveOutput, archive); err != nil {
			_, _ = fmt.Fprintln(errOut, err)
			return 5
		}
	}
	if code := outputValue(bundle.Manifest, "-", out, errOut); code != 0 {
		return code
	}
	if a.withUI && (stage != nil || hasHTMLReview(status)) {
		snapshot, err := bundle.SnapshotContext(reportCtx)
		var result engine.Result
		if err == nil {
			err = bundle.Content.DecodeContext(reportCtx, archive.ResultRef, &result)
		}
		var details engine.RunDetails
		if err == nil {
			details, err = bundle.RunDetailsContext(reportCtx, archive)
		}
		if err != nil {
			if code := contextExit(ctx, errOut); code != 0 {
				return code
			}
			_, _ = fmt.Fprintln(errOut, "HTML report inputs could not be read:", err)
			return 5
		}
		if code := showReviewHTML(ctx, snapshot.Snapshot, result, details, stage, errOut); code != 0 {
			return code
		}
	}
	if stage != nil {
		if code := contextExit(ctx, errOut); code != 0 {
			return code
		}
	}
	switch status {
	case "complete":
		return 0
	case "partial":
		return 3
	case "unknown":
		return 4
	default:
		return 4
	}
}

func validateBundleOutput(directory, path string) error {
	if path == "" || path == "-" {
		return nil
	}
	resolved, err := physicalArchivePath(path)
	if err != nil {
		return err
	}
	// Bundle storage makes the root absolute and cleans it before filesystem access.
	directory, err = filepath.Abs(directory)
	if err != nil {
		return err
	}
	directory, err = physicalArchivePath(directory)
	if err != nil {
		return err
	}
	if bundleProtectedPathAlias(resolved, directory) {
		return errors.New("bundle output aliases protected input or state")
	}
	for _, name := range []string{"bundle.json", "plan.json", "invocation.json", "ai-invocation.json", "writer.lock", "state.json", "content", "execution"} {
		protected := filepath.Join(directory, name)
		if bundleProtectedPathAlias(resolved, protected) || (name == "content" || name == "execution") && withinDirectory(protected, resolved, bundleProtectedPathAlias) {
			return errors.New("bundle output aliases protected input or state")
		}
	}
	return nil
}

func bundleProtectedPathAlias(left, right string) bool {
	return strings.EqualFold(left, right) || archivePathsAlias(left, right)
}

func withinDirectory(directory, path string, aliases func(string, string) bool) bool {
	for {
		if aliases(directory, path) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

func cpuMilliseconds() int64 {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) != nil {
		return 0
	}
	return usage.Utime.Sec*1000 + int64(usage.Utime.Usec)/1000 + usage.Stime.Sec*1000 + int64(usage.Stime.Usec)/1000
}
