package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

// FinishStaticContext commits a local-only archive and reuses it on repeated calls.
func (b *BundleStore) FinishStaticContext(ctx context.Context) (StaticBundleArchive, error) {
	stage, err := b.staticArchiveStage(ctx)
	if err != nil {
		return StaticBundleArchive{}, err
	}
	if b.Manifest.FinishedAt != nil || b.Manifest.Entries[EntryArchive].Sha256 != "" {
		return b.readStaticArchive(ctx, stage)
	}
	finished := time.Now().UTC()
	archive := b.newStaticArchive(stage, finished)
	ref, err := b.Content.PutJSONContext(ctx, archive)
	if err != nil {
		return StaticBundleArchive{}, err
	}
	b.Manifest.Entries[EntryArchive] = ref
	b.Manifest.Status, b.Manifest.FinishedAt = archive.Status, &finished
	return archive, b.SaveManifestContext(ctx)
}

// StaticArchiveContext reads a verified local archive without opening provider state.
func (b *BundleStore) StaticArchiveContext(ctx context.Context) (StaticBundleArchive, error) {
	stage, err := b.staticArchiveStage(ctx)
	if err != nil {
		return StaticBundleArchive{}, err
	}
	return b.readStaticArchive(ctx, stage)
}

func (b *BundleStore) staticArchiveStage(ctx context.Context) (*StaticStage, error) {
	stage, err := b.StaticStageContext(ctx)
	if err != nil {
		return nil, err
	}
	if stage == nil || stage.AIAllowed() || b.Manifest.PlanHash != "" ||
		b.Manifest.PlanFileSha256 != "" || b.Manifest.AIInvocationSHA256 != "" {
		return nil, errors.New("bundle has no local-only decision")
	}
	for _, name := range []string{EntryPlan, EntryResult, EntryDocument} {
		if _, ok := b.Manifest.Entries[name]; ok {
			return nil, errors.New("local-only bundle contains provider artifacts")
		}
	}
	for _, name := range []string{PlanFileName, "execution"} {
		if _, err := os.Lstat(filepath.Join(b.Directory, name)); !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("local-only bundle contains provider state")
		}
	}
	return stage, nil
}

func (b *BundleStore) newStaticArchive(stage *StaticStage, finished time.Time) StaticBundleArchive {
	m := b.Manifest
	status := string(stage.Report.Status)
	if stage.Decision == AIStopped && stage.Report.Status != staticanalysis.Partial {
		status = "stopped"
	}
	return StaticBundleArchive{
		SchemaVersion: 2, Kind: "StaticReviewArchive", Producer: Identity(), Compatibility: Contract(),
		RunID: m.RunID, PassID: m.PassID, BaseSha: m.BaseSha, StartSha: m.StartSha, HeadSha: m.HeadSha,
		Status: status, Decision: stage.Decision, StartedAt: m.StartedAt, FinishedAt: finished,
		StaticRef: m.Entries[EntryStatic],
	}
}

func (b *BundleStore) readStaticArchive(ctx context.Context, stage *StaticStage) (StaticBundleArchive, error) {
	var archive StaticBundleArchive
	ref, ok := b.Manifest.Entries[EntryArchive]
	if !ok || b.Manifest.FinishedAt == nil {
		return archive, errors.New("local archive has no committed completion")
	}
	if err := b.Content.DecodeContext(ctx, ref, &archive); err != nil {
		return archive, err
	}
	expected := b.newStaticArchive(stage, *b.Manifest.FinishedAt)
	if !matchesCommittedStaticArchive(archive, expected, b.Manifest.Status) {
		return archive, errors.New("local archive differs from its committed result")
	}
	return archive, ctx.Err()
}

func matchesCommittedStaticArchive(archive, expected StaticBundleArchive, status string) bool {
	compatible := archive.SchemaVersion == expected.SchemaVersion && archive.Kind == expected.Kind &&
		archive.Compatibility == expected.Compatibility
	sameRun := archive.RunID == expected.RunID && archive.PassID == expected.PassID
	sameSource := archive.BaseSha == expected.BaseSha && archive.StartSha == expected.StartSha &&
		archive.HeadSha == expected.HeadSha
	sameDecision := archive.Status == expected.Status && archive.Status == status && archive.Decision == expected.Decision
	sameCompletion := archive.StartedAt.Equal(expected.StartedAt) && archive.FinishedAt.Equal(expected.FinishedAt) &&
		sameBundleRef(archive.StaticRef, expected.StaticRef)
	sameInput := compatible && sameRun && sameSource
	return sameInput && sameDecision && sameCompletion
}
