package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func (o bundleOutput) archive(ctx context.Context, fail bundleFailure) int {
	a := o.args
	bundle, err := engine.OpenBundle(a.artifactsDir, "")
	if err != nil {
		return fail(phaseArchive, err)
	}
	identity := bundle.Manifest.InvocationSha256
	lease, err := runstore.Open(bundle.Directory, identity)
	if err != nil {
		return fail(phaseArchive, err)
	}
	defer lease.Close()
	// Exporting an existing bundle must retain resource limits chosen for its invocation.
	bundle, err = engine.OpenBundle(a.artifactsDir, "")
	if err != nil {
		return fail(phaseArchive, err)
	}
	if bundle.Manifest.InvocationSha256 != identity {
		return fail(phaseArchive, errors.New("saved bundle identity changed while opening its archive"))
	}
	if _, err := bundle.InvocationBytesContext(ctx); err != nil {
		return fail(phaseArchive, err)
	}
	archive, stage, err := prepareBundleArchive(ctx, bundle, a)
	if err != nil {
		return fail(phaseArchive, err)
	}
	exporter := engine.Identity()
	bundle.Manifest.Exporter = &exporter
	if err = bundle.SaveManifestContext(ctx); err != nil {
		return fail(phaseArchive, err)
	}
	if a.output != "" && a.output != stdioPath {
		if err = runstore.AtomicJSONContext(ctx, a.output, archive); err != nil {
			return fail(phaseArchive, err)
		}
	}
	if a.exportDir != "" {
		if err = bundle.ExportPublic(a.exportDir); err != nil {
			return fail(phaseExport, err)
		}
	}
	if code := outputValue(bundle.Manifest, stdioPath, o.out, o.errOut); code != 0 {
		return code
	}
	if stage != nil {
		return contextExit(ctx, o.errOut)
	}
	return 0
}

func prepareBundleArchive(ctx context.Context, bundle *engine.BundleStore, a arguments,
) (any, *engine.StaticStage, error) {
	stage, err := bundle.StaticStageContext(ctx)
	if err != nil {
		return nil, nil, err
	}
	if stage != nil {
		cwd, err := os.Getwd()
		if err != nil {
			return nil, nil, err
		}
		if err := guardStaticOutput(cwd, a.output, a.exportDir); err != nil {
			return nil, nil, err
		}
		if !stage.AIAllowed() {
			archive, err := bundle.FinishStaticContext(ctx)
			return archive, stage, err
		}
	}
	archive, err := loadBundleArchive(ctx, bundle, a)
	if err != nil {
		return nil, nil, err
	}
	bundle.Manifest.Status = engine.ReviewStatus(stage, archive.Status, "")
	return archive, stage, nil
}

func loadBundleArchive(ctx context.Context, bundle *engine.BundleStore, a arguments) (engine.BundleArchive, error) {
	plan, err := bundle.LoadPlanContext(ctx)
	if err != nil {
		return engine.BundleArchive{}, err
	}
	if err := archiveRouteCheck(a)(plan.Route); err != nil {
		return engine.BundleArchive{}, err
	}
	executionDir := filepath.Join(bundle.Directory, bundleExecutionDir)
	if _, err := os.Lstat(filepath.Join(executionDir, runStateFile)); errors.Is(err, os.ErrNotExist) {
		return bundle.PublicArchive(plan)
	} else if err != nil {
		return engine.BundleArchive{}, err
	}
	return bundle.ExportArchive(plan, executionDir)
}

func (o bundleOutput) finishStatic(ctx context.Context, bundle *engine.BundleStore,
	archive engine.StaticBundleArchive, stage *engine.StaticStage) int {
	a := o.args
	if err := writeStaticBundleFiles(ctx, archive, a); err != nil {
		if code := contextExit(ctx, o.errOut); code != 0 {
			return code
		}
		_, _ = fmt.Fprintln(o.errOut, err)
		return 5
	}
	if code := outputValue(bundle.Manifest, stdioPath, o.out, o.errOut); code != 0 {
		return code
	}
	if code := contextExit(ctx, o.errOut); code != 0 {
		return code
	}
	if a.withUI {
		snapshot, err := bundle.SnapshotContext(ctx)
		if err != nil {
			if code := contextExit(ctx, o.errOut); code != 0 {
				return code
			}
			_, _ = fmt.Fprintln(o.errOut, bundleHTMLReadError, err)
			return 5
		}
		details := engine.RunDetails{StartedAt: archive.StartedAt, FinishedAt: archive.FinishedAt}
		if code := showReviewHTML(ctx, snapshot.Snapshot, engine.Result{}, details, stage, o.errOut); code != 0 {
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

func writeStaticBundleFiles(ctx context.Context, archive engine.StaticBundleArchive, a arguments) error {
	if a.output != "" && a.output != stdioPath {
		value := bundleReference(archive.RunID, archive.PassID, archive.Status)
		value[jsonStaticRef] = archive.StaticRef
		if err := runstore.AtomicJSONContext(ctx, a.output, value); err != nil {
			return err
		}
	}
	if a.archiveOutput != "" {
		return runstore.AtomicJSONContext(ctx, a.archiveOutput, archive)
	}
	return nil
}

func bundleReference(runID, passID, status string) map[string]any {
	return map[string]any{
		jsonSchemaVersion: 2, jsonKind: kindReviewResultReference,
		jsonRunID: runID, jsonPassID: passID, jsonStatus: status,
	}
}

func (o bundleOutput) writeReference(manifest engine.ArtifactBundle, status string) int {
	a := o.args
	if a.output == "" || a.output == stdioPath {
		return 0
	}
	value := bundleReference(manifest.RunID, manifest.PassID, status)
	if ref, ok := manifest.Entries[engine.EntryResult]; ok {
		value["resultRef"] = ref
	}
	if ref, ok := manifest.Entries[engine.EntryStatic]; ok {
		value[jsonStaticRef] = ref
	}
	return outputValue(value, a.output, o.out, o.errOut)
}

func (o bundleOutput) finish(ctx context.Context, bundle *engine.BundleStore,
	archive engine.BundleArchive, stage *engine.StaticStage) int {
	a, errOut := o.args, o.errOut
	status := engine.ReviewStatus(stage, archive.Status, "")
	if status != bundle.Manifest.Status {
		bundle.Manifest.Status = status
		if err := bundle.SaveManifestContext(bundlePublicationContext(ctx, stage)); err != nil {
			_, _ = fmt.Fprintln(errOut, err)
			return 5
		}
	}
	if code := o.writeOutputs(bundle.Manifest, archive); code != 0 {
		return code
	}
	if a.withUI && (stage != nil || hasHTMLReview(status)) {
		if code := showBundleHTML(ctx, bundle, archive, stage, errOut); code != 0 {
			return code
		}
	}
	if stage != nil {
		if code := contextExit(ctx, errOut); code != 0 {
			return code
		}
	}
	switch status {
	case statusComplete:
		return 0
	case statusPartial:
		return 3
	default:
		return 4
	}
}

func (o bundleOutput) writeOutputs(manifest engine.ArtifactBundle, archive engine.BundleArchive) int {
	a, out, errOut := o.args, o.out, o.errOut
	if code := o.writeReference(manifest, manifest.Status); code != 0 {
		return code
	}
	if a.archiveOutput != "" {
		if err := runstore.AtomicJSON(a.archiveOutput, archive); err != nil {
			_, _ = fmt.Fprintln(errOut, err)
			return 5
		}
	}
	return outputValue(manifest, stdioPath, out, errOut)
}

func bundlePublicationContext(ctx context.Context, stage *engine.StaticStage) context.Context {
	if stage != nil {
		return context.WithoutCancel(ctx)
	}
	return ctx
}

func showBundleHTML(ctx context.Context, bundle *engine.BundleStore, archive engine.BundleArchive,
	stage *engine.StaticStage, errOut io.Writer,
) int {
	reportCtx := bundlePublicationContext(ctx, stage)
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
		_, _ = fmt.Fprintln(errOut, bundleHTMLReadError, err)
		return 5
	}
	return showReviewHTML(ctx, snapshot.Snapshot, result, details, stage, errOut)
}
