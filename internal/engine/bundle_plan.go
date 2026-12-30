package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

const (
	bundlePlanHashPrefix = "review-plan-v2\n"
	bundlePlanKind       = "ReviewPlan"
)

// SavePlan uses a background context for callers without cancellation support.
func (b *BundleStore) SavePlan(plan Plan) error {
	return b.SavePlanContext(context.Background(), plan)
}

// SavePlanContext stores prepared inputs and plan identity for reproducible execution and resume.
func (b *BundleStore) SavePlanContext(ctx context.Context, plan Plan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	sameSource := b.Manifest.BaseSha == plan.Document.BaseSha && b.Manifest.StartSha == plan.Document.StartSha &&
		b.Manifest.HeadSha == plan.Document.HeadSha
	if b.Manifest.BaseSha != "" && !sameSource {
		return errors.New("plan source differs from the saved snapshot")
	}
	if err := plan.ValidateStaticStageContext(ctx); err != nil {
		return err
	}
	staticRef, err := staticRefForPlan(ctx, b, plan)
	if err != nil {
		return err
	}
	b.Manifest.BaseSha = plan.Document.BaseSha
	b.Manifest.StartSha = plan.Document.StartSha
	b.Manifest.HeadSha = plan.Document.HeadSha
	b.document = plan.Document
	document, err := savePlanDocument(ctx, b, plan)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	b.Manifest.Entries[EntryDocument] = document
	b.Manifest.RunID, b.Manifest.PassID = plan.RunID, plan.PassID
	b.Manifest.SelectionVersion = plan.Document.SelectionVersion
	if err = b.SaveManifestContext(ctx); err != nil {
		return err
	}
	return saveBundlePlan(ctx, b, plan, document, staticRef)
}

func staticRefForPlan(ctx context.Context, b *BundleStore, plan Plan) (*runstore.ContentRef, error) {
	stage, err := b.StaticStageContext(ctx)
	if err != nil {
		return nil, err
	}
	if stage == nil {
		if plan.Static != nil {
			return nil, errors.New("plan has no matching static artifact")
		}
		return nil, nil
	}
	if !stage.AIAllowed() || b.Manifest.AIInvocationSHA256 == "" ||
		plan.Static == nil || plan.Static.Digest != stage.Digest {
		return nil, errors.New("plan does not match the saved static decision")
	}
	ref := b.Manifest.Entries[EntryStatic]
	return &ref, nil
}

func savePlanDocument(ctx context.Context, b *BundleStore, plan Plan) (runstore.ContentRef, error) {
	doc := Document{1, DocumentKind, plan.Producer, plan.Compatibility, plan.Document, nil}
	if len(plan.Prepared.Batches) > 0 {
		doc.Task = plan.Prepared.Batches[0].Input.Task
	}
	if existing, ok := b.Manifest.Entries[EntryDocument]; ok {
		original, err := b.SharedDocumentContext(ctx)
		if err != nil {
			return runstore.ContentRef{}, err
		}
		savedJSON, err := json.Marshal(original.Document)
		if err != nil {
			return runstore.ContentRef{}, err
		}
		if err = ctx.Err(); err != nil {
			return runstore.ContentRef{}, err
		}
		planJSON, err := json.Marshal(plan.Document)
		if err != nil {
			return runstore.ContentRef{}, err
		}
		if !bytes.Equal(savedJSON, planJSON) {
			return runstore.ContentRef{}, errors.New("shared document is immutable")
		}
		return existing, nil
	}
	if err := ctx.Err(); err != nil {
		return runstore.ContentRef{}, err
	}
	return b.putDocumentContext(ctx, doc)
}

func saveBundlePlan(
	ctx context.Context, b *BundleStore, plan Plan, document runstore.ContentRef, staticRef *runstore.ContentRef,
) error {
	stored := BundlePlan{
		SchemaVersion: 2, Kind: bundlePlanKind, Producer: plan.Producer, Compatibility: plan.Compatibility,
		RunID: plan.RunID, PassID: plan.PassID, DocumentRef: document, Route: plan.Route,
		Prepared: BundlePreparedPlan{
			Version: plan.Prepared.Version, Purpose: plan.Prepared.Purpose, GraphSha256: plan.Prepared.GraphSha256,
			Batches: []runstore.ContentRef{}, Limitations: plan.Prepared.Limitations, IsComplete: plan.Prepared.IsComplete,
			GraphPreflight: plan.Prepared.GraphPreflight, SplitReason: plan.Prepared.SplitReason,
		},
		DeadlineSeconds: plan.DeadlineSeconds, StaticRef: staticRef,
	}
	for _, batch := range plan.Prepared.Batches {
		if err := ctx.Err(); err != nil {
			return err
		}
		ref, err := b.Content.PutJSONContext(ctx, packPreparedBatch(b, batch))
		if err != nil {
			return err
		}
		stored.Prepared.Batches = append(stored.Prepared.Batches, ref)
	}
	ref, err := writeBundlePlanFile(ctx, b, stored)
	if err != nil {
		return err
	}
	semantic, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	b.Manifest.Entries[EntryPlan] = ref
	b.Manifest.PlanHash = review.Hash(bundlePlanHashPrefix + string(semantic))
	b.Manifest.PlanFileSha256 = ref.Sha256
	b.Manifest.RunID, b.Manifest.PassID = plan.RunID, plan.PassID
	b.Manifest.SelectionVersion = plan.Document.SelectionVersion
	b.Manifest.Status = "planned"
	return b.SaveManifestContext(ctx)
}

func writeBundlePlanFile(ctx context.Context, b *BundleStore, stored BundlePlan) (runstore.ContentRef, error) {
	if err := ctx.Err(); err != nil {
		return runstore.ContentRef{}, err
	}
	planPath := filepath.Join(b.Directory, PlanFileName)
	if err := runstore.AtomicJSONContext(ctx, planPath, stored); err != nil {
		return runstore.ContentRef{}, err
	}
	raw, err := runstore.ReadPrivateContext(ctx, planPath, runstore.MaximumDocumentBytes)
	if err != nil {
		return runstore.ContentRef{}, err
	}
	if err = ctx.Err(); err != nil {
		return runstore.ContentRef{}, err
	}
	return b.Content.PutContext(ctx, bytes.NewReader(raw))
}

// LoadPlan uses a background context for callers without cancellation support.
func (b *BundleStore) LoadPlan() (Plan, error) {
	return b.LoadPlanContext(context.Background())
}

// LoadPlanContext validates saved plan metadata and resolves its content references.
func (b *BundleStore) LoadPlanContext(ctx context.Context) (Plan, error) {
	var plan Plan
	stored, err := readBundlePlan(ctx, b)
	if err != nil {
		return plan, err
	}
	var document Document
	if err = b.Content.DecodeContext(ctx, stored.DocumentRef, &document); err != nil {
		return plan, err
	}
	if err = ctx.Err(); err != nil {
		return plan, err
	}
	if !matchesSharedDocument(b, document) {
		return plan, errors.New("saved shared document belongs to a different source")
	}
	b.document = document.Document
	stage, err := loadPlanStaticStage(ctx, b, document.Document, stored.StaticRef)
	if err != nil {
		return plan, err
	}
	prepared := review.PreparedPlan{
		Version: stored.Prepared.Version, Purpose: stored.Prepared.Purpose, GraphSha256: stored.Prepared.GraphSha256,
		Limitations: stored.Prepared.Limitations, IsComplete: stored.Prepared.IsComplete,
		GraphPreflight: stored.Prepared.GraphPreflight, SplitReason: stored.Prepared.SplitReason,
		Batches: []review.PreparedBatch{},
	}
	for _, ref := range stored.Prepared.Batches {
		batch, err := b.ReadPreparedContext(ctx, ref)
		if err != nil {
			return plan, err
		}
		prepared.Batches = append(prepared.Batches, batch)
	}
	plan = Plan{
		Kind: bundlePlanKind, Producer: stored.Producer, Compatibility: stored.Compatibility,
		RunID: stored.RunID, PassID: stored.PassID, Document: b.document, Route: stored.Route, Prepared: prepared,
		DeadlineSeconds: stored.DeadlineSeconds, bundle: b,
	}
	plan.AttachStaticStage(stage)
	return plan, plan.ValidateContext(ctx)
}

func readBundlePlan(ctx context.Context, b *BundleStore) (BundlePlan, error) {
	var stored BundlePlan
	if err := ctx.Err(); err != nil {
		return stored, err
	}
	ref, ok := b.Manifest.Entries[EntryPlan]
	if !ok {
		return stored, errors.New("bundle plan is missing")
	}
	if err := b.Content.DecodeContext(ctx, ref, &stored); err != nil {
		return stored, err
	}
	if err := ctx.Err(); err != nil {
		return stored, err
	}
	raw, err := runstore.ReadPrivateContext(
		ctx, filepath.Join(b.Directory, PlanFileName), runstore.MaximumDocumentBytes,
	)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return stored, err
	}
	if err != nil || review.Hash(string(raw)) != b.Manifest.PlanFileSha256 || ref.Sha256 != b.Manifest.PlanFileSha256 {
		return stored, errors.New("saved physical bundle plan changed")
	}
	if !matchesPlanManifest(b, stored) {
		return stored, errors.New("saved bundle plan identity is invalid")
	}
	return stored, nil
}

func matchesPlanManifest(b *BundleStore, stored BundlePlan) bool {
	semantic, err := json.Marshal(stored)
	if err != nil || review.Hash(bundlePlanHashPrefix+string(semantic)) != b.Manifest.PlanHash {
		return false
	}
	compatible := stored.SchemaVersion == 2 && stored.Kind == bundlePlanKind && stored.Compatibility == Contract()
	sameRun := stored.RunID == b.Manifest.RunID && stored.PassID == b.Manifest.PassID
	return compatible && sameRun && stored.DeadlineSeconds == b.Manifest.DeadlineSeconds &&
		stored.DocumentRef.Sha256 == b.Manifest.Entries[EntryDocument].Sha256
}

func loadPlanStaticStage(
	ctx context.Context, b *BundleStore, document review.Document, staticRef *runstore.ContentRef,
) (*StaticStage, error) {
	var stage *StaticStage
	if _, ok := b.Manifest.Entries[EntrySnapshot]; ok {
		snapshot, err := b.SnapshotContext(ctx)
		if err != nil {
			return nil, err
		}
		source := snapshot.Snapshot
		if source.BaseSha != b.Manifest.BaseSha || source.StartSha != b.Manifest.StartSha ||
			source.HeadSha != b.Manifest.HeadSha || source.ManifestSha256 != document.ManifestSha256 {
			return nil, errors.New("shared document does not match its source snapshot")
		}
		stage, err = b.staticStageForSource(ctx, source)
		if err != nil {
			return nil, err
		}
	} else if b.hasStaticStage() {
		return nil, errors.New("saved static decision has no source snapshot")
	}
	if stage != nil {
		if !stage.AIAllowed() || b.Manifest.AIInvocationSHA256 == "" || staticRef == nil ||
			!sameBundleRef(*staticRef, b.Manifest.Entries[EntryStatic]) {
			return nil, errors.New("saved plan does not match its static decision")
		}
	} else if staticRef != nil {
		return nil, errors.New("saved plan has no matching static artifact")
	}
	return stage, nil
}

// RecoverPlanMetadata uses a background context for callers without cancellation support.
func (b *BundleStore) RecoverPlanMetadata() (bool, error) {
	return b.RecoverPlanMetadataContext(context.Background())
}

// RecoverPlanMetadataContext repairs the manifest if an interruption left a verified plan on disk.
func (b *BundleStore) RecoverPlanMetadataContext(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, ok := b.Manifest.Entries[EntryPlan]; ok {
		return true, nil
	}
	raw, err := runstore.ReadPrivateContext(
		ctx, filepath.Join(b.Directory, PlanFileName), runstore.MaximumDocumentBytes,
	)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	stored, err := readUncommittedBundlePlan(raw, b)
	if err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	ref, err := b.Content.PutContext(ctx, bytes.NewReader(raw))
	if err != nil {
		return false, err
	}
	semantic, err := json.Marshal(stored)
	if err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	b.Manifest.Entries[EntryPlan] = ref
	b.Manifest.PlanHash = review.Hash(bundlePlanHashPrefix + string(semantic))
	b.Manifest.PlanFileSha256 = ref.Sha256
	if _, err = b.LoadPlanContext(ctx); err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	return true, b.SaveManifestContext(ctx)
}

func readUncommittedBundlePlan(raw []byte, b *BundleStore) (BundlePlan, error) {
	var stored BundlePlan
	decoded := json.Unmarshal(raw, &stored) == nil
	compatible := stored.SchemaVersion == 2 && stored.Kind == bundlePlanKind
	sameDocument := stored.DocumentRef.Sha256 == b.Manifest.Entries[EntryDocument].Sha256
	sameRun := stored.RunID == b.Manifest.RunID && stored.PassID == b.Manifest.PassID
	if !decoded || !compatible || !sameDocument || !sameRun {
		return stored, errors.New("uncommitted physical plan does not match its invocation")
	}
	return stored, nil
}

// PlanBytes uses a background context for callers without cancellation support.
func (b *BundleStore) PlanBytes() ([]byte, error) {
	return b.PlanBytesContext(context.Background())
}

// PlanBytesContext reads the stored plan bytes without reconstructing source and batch content.
func (b *BundleStore) PlanBytesContext(ctx context.Context) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ref, ok := b.Manifest.Entries[EntryPlan]
	if !ok {
		return nil, fmt.Errorf("bundle plan is missing")
	}
	return b.Content.BytesContext(ctx, ref)
}
