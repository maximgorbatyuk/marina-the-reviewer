package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

// ReviewArtifactBundleVersion identifies the bundle wire format for offline import and export.
const ReviewArtifactBundleVersion = 2

// ArtifactBundle binds content references and plan metadata so a review can move between machines.
type ArtifactBundle struct {
	SchemaVersion      int                            `json:"schemaVersion"`
	Kind               string                         `json:"kind"`
	Producer           Producer                       `json:"producer"`
	Compatibility      Compatibility                  `json:"compatibility"`
	InvocationSha256   string                         `json:"invocationSha256"`
	RunID              string                         `json:"runId"`
	PassID             string                         `json:"passId"`
	BaseSha            string                         `json:"baseSha"`
	StartSha           string                         `json:"startSha"`
	HeadSha            string                         `json:"headSha"`
	SelectionVersion   int                            `json:"selectionVersion"`
	PlanHash           string                         `json:"planHash"`
	PlanFileSha256     string                         `json:"planFileSha256"`
	Status             string                         `json:"status"`
	StartedAt          time.Time                      `json:"startedAt"`
	FinishedAt         *time.Time                     `json:"finishedAt,omitempty"`
	DeadlineSeconds    int                            `json:"deadlineSeconds"`
	ResourcePolicy     BundleResourcePolicy           `json:"resourcePolicy"`
	Exporter           *Producer                      `json:"exporter,omitempty"`
	Entries            map[string]runstore.ContentRef `json:"entries"`
	Mode               ReviewMode                     `json:"mode,omitempty"`
	StaticDigest       string                         `json:"staticDigest,omitempty"`
	RepositorySHA256   string                         `json:"repositorySha256,omitempty"`
	AIInvocationSHA256 string                         `json:"aiInvocationSha256,omitempty"`
}

// BundlePlan stores plan identity with content references to avoid copying large source documents.
type BundlePlan struct {
	SchemaVersion   int                  `json:"schemaVersion"`
	Kind            string               `json:"kind"`
	Producer        Producer             `json:"producer"`
	Compatibility   Compatibility        `json:"compatibility"`
	RunID           string               `json:"runId"`
	PassID          string               `json:"passId"`
	DocumentRef     runstore.ContentRef  `json:"documentRef"`
	Route           config.Route         `json:"route"`
	Prepared        BundlePreparedPlan   `json:"prepared"`
	DeadlineSeconds int                  `json:"deadlineSeconds"`
	StaticRef       *runstore.ContentRef `json:"staticRef,omitempty"`
}

// BundlePreparedPlan keeps batch references and coverage metadata together for bundle validation.
type BundlePreparedPlan struct {
	Version        int                   `json:"version"`
	Purpose        int                   `json:"purpose"`
	GraphSha256    string                `json:"graphSha256"`
	Batches        []runstore.ContentRef `json:"batches"`
	Limitations    []string              `json:"limitations"`
	IsComplete     bool                  `json:"isComplete"`
	GraphPreflight json.RawMessage       `json:"graphPreflight"`
	SplitReason    *string               `json:"splitReason"`
}

// BundlePreparedBatch references prepared input content without duplicating it in the bundle manifest.
type BundlePreparedBatch struct {
	SchemaVersion  int                  `json:"schemaVersion"`
	Kind           string               `json:"kind"`
	DocumentSha256 string               `json:"documentSha256"`
	Batch          review.PreparedBatch `json:"batch"`
}

// BundleStore coordinates bundle state and content storage under one private directory.
type BundleStore struct {
	Directory string
	Content   *runstore.ContentStore
	Manifest  ArtifactBundle
	document  review.Document
}

// BundleResourcePolicy bounds stored content and execution time when opening a bundle.
type BundleResourcePolicy struct {
	MaximumUniqueBytes int64 `json:"maximumUniqueBytes"`
	MaximumParts       int   `json:"maximumParts"`
	MaximumPartBytes   int   `json:"maximumPartBytes"`
	DeadlineSeconds    int   `json:"deadlineSeconds"`
}

// DefaultBundleResourcePolicy provides bounded content and time limits for normal bundle operations.
func DefaultBundleResourcePolicy() BundleResourcePolicy {
	return BundleResourcePolicy{runstore.MaximumBundleBytes, runstore.MaximumContentParts, runstore.MaximumContentPartBytes, 3600}
}

// OpenBundle uses the default resource limits when opening private bundle storage.
func OpenBundle(directory, invocation string) (*BundleStore, error) {
	return OpenBundleWithPolicy(directory, invocation, DefaultBundleResourcePolicy())
}

// OpenBundleWithPolicy validates private bundle storage with explicit content and execution limits.
func OpenBundleWithPolicy(directory, invocation string, policy BundleResourcePolicy) (*BundleStore, error) {
	directory, err := filepath.Abs(directory)
	if err != nil {
		return nil, err
	}
	b := &BundleStore{Directory: directory}
	raw, err := runstore.ReadPrivate(filepath.Join(directory, "bundle.json"), runstore.MaximumDocumentBytes)
	if errors.Is(err, os.ErrNotExist) {
		b.Manifest = ArtifactBundle{SchemaVersion: 2, Kind: "ReviewArtifactBundle", Producer: Identity(), Compatibility: Contract(), InvocationSha256: invocation, RunID: UUID(), PassID: UUID(), SelectionVersion: review.CurrentSelectionVersion, Entries: map[string]runstore.ContentRef{}, Status: "prepared", StartedAt: time.Now().UTC(), DeadlineSeconds: policy.DeadlineSeconds, ResourcePolicy: policy}
	} else {
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &b.Manifest) != nil || b.Manifest.SchemaVersion != 2 || b.Manifest.Kind != "ReviewArtifactBundle" || b.Manifest.Compatibility != Contract() || b.Manifest.Entries == nil || b.Manifest.StartedAt.IsZero() || b.Manifest.DeadlineSeconds < 1 || b.Manifest.DeadlineSeconds > 86400 {
			return nil, errors.New("saved bundle contract is invalid")
		}
		if invocation != "" && (b.Manifest.InvocationSha256 != invocation || b.Manifest.ResourcePolicy != policy) {
			return nil, errors.New("saved bundle belongs to a different invocation or resource policy")
		}
		policy = b.Manifest.ResourcePolicy
	}
	if policy.DeadlineSeconds < 1 || policy.DeadlineSeconds > 86400 || policy.MaximumPartBytes != runstore.MaximumContentPartBytes || b.Manifest.DeadlineSeconds != policy.DeadlineSeconds {
		return nil, errors.New("bundle resource policy is invalid")
	}
	b.Content, err = runstore.NewContentStoreWithLimits(directory, runstore.ContentLimits{MaximumUniqueBytes: policy.MaximumUniqueBytes, MaximumParts: policy.MaximumParts})
	if err != nil {
		return nil, err
	}
	return b, nil
}

// SaveManifest uses a background context for callers without cancellation support.
func (b *BundleStore) SaveManifest() error {
	return b.SaveManifestContext(context.Background())
}

// SaveManifestContext writes the manifest atomically so interrupted updates cannot replace it partially.
func (b *BundleStore) SaveManifestContext(ctx context.Context) error {
	return runstore.AtomicJSONContext(ctx, filepath.Join(b.Directory, "bundle.json"), b.Manifest)
}

// SaveSnapshot uses a background context for callers without cancellation support.
func (b *BundleStore) SaveSnapshot(snapshot Snapshot) error {
	return b.SaveSnapshotContext(context.Background(), snapshot)
}

// SaveSnapshotContext stores pinned source content for reproducible later review steps.
func (b *BundleStore) SaveSnapshotContext(ctx context.Context, snapshot Snapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	ref, err := b.Content.PutJSONContext(ctx, snapshot)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	b.Manifest.Entries["snapshot"] = ref
	b.Manifest.BaseSha, b.Manifest.StartSha, b.Manifest.HeadSha = snapshot.Snapshot.BaseSha, snapshot.Snapshot.StartSha, snapshot.Snapshot.HeadSha
	return b.SaveManifestContext(ctx)
}

// Snapshot uses a background context for callers without cancellation support.
func (b *BundleStore) Snapshot() (Snapshot, error) {
	return b.SnapshotContext(context.Background())
}

// SnapshotContext reconstructs pinned source data from validated bundle content references.
func (b *BundleStore) SnapshotContext(ctx context.Context) (Snapshot, error) {
	var snapshot Snapshot
	if err := ctx.Err(); err != nil {
		return snapshot, err
	}
	ref, ok := b.Manifest.Entries["snapshot"]
	if !ok {
		return snapshot, errors.New("bundle source snapshot is missing")
	}
	if err := b.Content.DecodeContext(ctx, ref, &snapshot); err != nil {
		return snapshot, err
	}
	if snapshot.Kind != "ReviewSnapshot" || snapshot.SchemaVersion != 1 || snapshot.Compatibility != Contract() {
		return snapshot, errors.New("bundle source snapshot contract is invalid")
	}
	return snapshot, review.ValidateSnapshotContext(ctx, snapshot.Snapshot)
}

// SaveStaticStageContext commits both content references together, before a provider can be selected.
func (b *BundleStore) SaveStaticStageContext(ctx context.Context, snapshot Snapshot, stage *StaticStage, repository string) error {
	if stage == nil || (stage.Mode != ModeStatic && stage.Mode != ModeAll) || b.Manifest.InvocationSha256 != "" {
		return errors.New("bundle cannot replace its saved static invocation")
	}
	if snapshot.Kind != "ReviewSnapshot" || snapshot.SchemaVersion != 1 || snapshot.Compatibility != Contract() {
		return errors.New("bundle source snapshot contract is invalid")
	}
	source := snapshot.Snapshot
	if err := review.ValidateSnapshotContext(ctx, source); err != nil {
		return err
	}
	if err := stage.ValidateContext(ctx, source.BaseSha, source.StartSha, source.HeadSha, source.ManifestSha256); err != nil {
		return err
	}
	snapshotRef, err := b.Content.PutJSONContext(ctx, snapshot)
	if err != nil {
		return err
	}
	stageRef, err := b.Content.PutJSONContext(ctx, stage)
	if err != nil {
		return err
	}
	b.Manifest.Entries["snapshot"], b.Manifest.Entries["static"] = snapshotRef, stageRef
	b.Manifest.BaseSha, b.Manifest.StartSha, b.Manifest.HeadSha = source.BaseSha, source.StartSha, source.HeadSha
	b.Manifest.Mode, b.Manifest.StaticDigest = stage.Mode, stage.Digest
	b.Manifest.RepositorySHA256 = review.Hash(repository)
	b.Manifest.InvocationSha256 = b.staticInvocationHash()
	return b.SaveManifestContext(ctx)
}

func (b *BundleStore) staticInvocationHash() string {
	m := b.Manifest
	data, _ := json.Marshal(struct {
		Mode                                        ReviewMode
		Repository, Base, Start, Head, StaticDigest string
		Policy                                      BundleResourcePolicy
	}{m.Mode, m.RepositorySHA256, m.BaseSha, m.StartSha, m.HeadSha, m.StaticDigest, m.ResourcePolicy})
	return review.Hash("static-bundle-v1\n" + string(data))
}

func (b *BundleStore) hasStaticStage() bool {
	_, hasRef := b.Manifest.Entries["static"]
	return hasRef || b.Manifest.Mode != "" || b.Manifest.StaticDigest != "" || b.Manifest.RepositorySHA256 != "" || b.Manifest.AIInvocationSHA256 != ""
}

// StaticStageContext verifies the artifact and its source before a saved decision is used.
func (b *BundleStore) StaticStageContext(ctx context.Context) (*StaticStage, error) {
	if !b.hasStaticStage() {
		return nil, ctx.Err()
	}
	snapshot, err := b.SnapshotContext(ctx)
	if err != nil {
		return nil, err
	}
	return b.staticStageForSource(ctx, snapshot.Snapshot)
}

func (b *BundleStore) staticStageForSource(ctx context.Context, source review.Snapshot) (*StaticStage, error) {
	if !b.hasStaticStage() {
		return nil, ctx.Err()
	}
	m := b.Manifest
	ref, ok := m.Entries["static"]
	if !ok || m.Mode != ModeStatic && m.Mode != ModeAll || m.RepositorySHA256 == "" ||
		m.StaticDigest == "" || m.InvocationSha256 != b.staticInvocationHash() ||
		m.BaseSha != source.BaseSha || m.StartSha != source.StartSha || m.HeadSha != source.HeadSha {
		return nil, errors.New("saved static bundle identity is invalid")
	}
	var stage StaticStage
	if err := b.Content.DecodeContext(ctx, ref, &stage); err != nil {
		return nil, err
	}
	if stage.Mode != m.Mode || stage.Digest != m.StaticDigest {
		return nil, errors.New("saved static result differs from its bundle")
	}
	if err := stage.ValidateContext(ctx, source.BaseSha, source.StartSha, source.HeadSha, source.ManifestSha256); err != nil {
		return nil, err
	}
	return &stage, nil
}

func sameBundleRef(a, b runstore.ContentRef) bool {
	return a.Sha256 == b.Sha256 && a.ByteLength == b.ByteLength && slices.Equal(a.Parts, b.Parts)
}

// SharedDocument uses a background context for callers without cancellation support.
func (b *BundleStore) SharedDocument() (Document, error) {
	return b.SharedDocumentContext(context.Background())
}

// SharedDocumentContext reconstructs shared analysis content so batches use the same source baseline.
func (b *BundleStore) SharedDocumentContext(ctx context.Context) (Document, error) {
	var document Document
	if err := ctx.Err(); err != nil {
		return document, err
	}
	ref, ok := b.Manifest.Entries["document"]
	if !ok {
		return document, errors.New("shared document is missing")
	}
	if err := b.Content.DecodeContext(ctx, ref, &document); err != nil {
		return document, err
	}
	if err := ctx.Err(); err != nil {
		return document, err
	}
	if document.Kind != "ReviewDocument" || document.SchemaVersion != 1 || document.Compatibility != Contract() || document.Document.BaseSha != b.Manifest.BaseSha || document.Document.StartSha != b.Manifest.StartSha || document.Document.HeadSha != b.Manifest.HeadSha || document.Document.SelectionVersion != b.Manifest.SelectionVersion {
		return document, errors.New("shared document identity is invalid")
	}
	return document, nil
}

// PackPrepared moves prepared batch content into the bundle to avoid repeated inline storage.
func (b *BundleStore) PackPrepared(prepared review.PreparedBatch) (runstore.ContentRef, error) {
	prepared.Input.Graph = review.Graph{Nodes: []review.GraphNode{}, Edges: []review.GraphEdge{}, Limitations: []string{}, Sha256: prepared.Input.Graph.Sha256}
	return b.Content.PutJSON(BundlePreparedBatch{2, "ReviewPreparedBatch", b.Manifest.Entries["document"].Sha256, prepared})
}

// ReadPrepared uses a background context for callers without cancellation support.
func (b *BundleStore) ReadPrepared(ref runstore.ContentRef) (review.PreparedBatch, error) {
	return b.ReadPreparedContext(context.Background(), ref)
}

// ReadPreparedContext resolves prepared batch references and verifies the stored content.
func (b *BundleStore) ReadPreparedContext(ctx context.Context, ref runstore.ContentRef) (review.PreparedBatch, error) {
	var stored BundlePreparedBatch
	if err := ctx.Err(); err != nil {
		return review.PreparedBatch{}, err
	}
	if err := b.Content.DecodeContext(ctx, ref, &stored); err != nil {
		return review.PreparedBatch{}, err
	}
	if err := ctx.Err(); err != nil {
		return review.PreparedBatch{}, err
	}
	batch := stored.Batch
	g := batch.Input.Graph
	d := b.document
	if stored.SchemaVersion != 2 || stored.Kind != "ReviewPreparedBatch" || stored.DocumentSha256 != b.Manifest.Entries["document"].Sha256 || len(g.Nodes) != 0 || len(g.Edges) != 0 || len(g.Limitations) != 0 || g.Sha256 != d.Graph.Sha256 || batch.Input.Batch.GraphSha256 != d.Graph.Sha256 || batch.Input.BaseSha != d.BaseSha || batch.Input.StartSha != d.StartSha || batch.Input.HeadSha != d.HeadSha || batch.Input.ManifestSha256 != d.ManifestSha256 {
		return batch, errors.New("prepared reference does not match its shared document")
	}
	batch.Input.Graph = d.Graph
	serialized, err := review.SerializeInputContext(ctx, batch.Input)
	if err != nil {
		return batch, err
	}
	if batch.InputSha256 != review.Hash(batch.UserPrompt) || batch.UserPrompt != serialized {
		return batch, errors.New("prepared reference input hash is invalid")
	}
	if err := ctx.Err(); err != nil {
		return review.PreparedBatch{}, err
	}
	return batch, nil
}

// SavePlan uses a background context for callers without cancellation support.
func (b *BundleStore) SavePlan(plan Plan) error {
	return b.SavePlanContext(context.Background(), plan)
}

// SavePlanContext stores prepared inputs and plan identity for reproducible execution and resume.
func (b *BundleStore) SavePlanContext(ctx context.Context, plan Plan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if b.Manifest.BaseSha != "" && (b.Manifest.BaseSha != plan.Document.BaseSha || b.Manifest.StartSha != plan.Document.StartSha || b.Manifest.HeadSha != plan.Document.HeadSha) {
		return errors.New("plan source differs from the saved snapshot")
	}
	if err := plan.ValidateStaticStageContext(ctx); err != nil {
		return err
	}
	stage, err := b.StaticStageContext(ctx)
	if err != nil {
		return err
	}
	var staticRef *runstore.ContentRef
	if stage != nil {
		if !stage.AIAllowed() || b.Manifest.AIInvocationSHA256 == "" || plan.Static == nil || plan.Static.Digest != stage.Digest {
			return errors.New("plan does not match the saved static decision")
		}
		value := b.Manifest.Entries["static"]
		staticRef = &value
	} else if plan.Static != nil {
		return errors.New("plan has no matching static artifact")
	}
	b.Manifest.BaseSha, b.Manifest.StartSha, b.Manifest.HeadSha = plan.Document.BaseSha, plan.Document.StartSha, plan.Document.HeadSha
	b.document = plan.Document
	doc := Document{1, "ReviewDocument", plan.Producer, plan.Compatibility, plan.Document, nil}
	if len(plan.Prepared.Batches) > 0 {
		doc.Task = plan.Prepared.Batches[0].Input.Task
	}
	var document runstore.ContentRef
	if existing, ok := b.Manifest.Entries["document"]; ok {
		original, e := b.SharedDocumentContext(ctx)
		if e != nil {
			return e
		}
		a, e := json.Marshal(original.Document)
		if e != nil {
			return e
		}
		if e = ctx.Err(); e != nil {
			return e
		}
		c, e := json.Marshal(plan.Document)
		if e != nil {
			return e
		}
		if !bytes.Equal(a, c) {
			return errors.New("shared document is immutable")
		}
		document = existing
	} else {
		if err = ctx.Err(); err != nil {
			return err
		}
		document, err = b.putDocumentContext(ctx, doc)
		if err != nil {
			return err
		}
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	b.Manifest.Entries["document"] = document
	b.Manifest.RunID, b.Manifest.PassID = plan.RunID, plan.PassID
	b.Manifest.SelectionVersion = plan.Document.SelectionVersion
	if err = b.SaveManifestContext(ctx); err != nil {
		return err
	}
	p := BundlePlan{2, "ReviewPlan", plan.Producer, plan.Compatibility, plan.RunID, plan.PassID, document, plan.Route,
		BundlePreparedPlan{plan.Prepared.Version, plan.Prepared.Purpose, plan.Prepared.GraphSha256, []runstore.ContentRef{}, plan.Prepared.Limitations, plan.Prepared.IsComplete, plan.Prepared.GraphPreflight, plan.Prepared.SplitReason}, plan.DeadlineSeconds, staticRef}
	for _, batch := range plan.Prepared.Batches {
		if err = ctx.Err(); err != nil {
			return err
		}
		prepared := batch
		prepared.Input.Graph = review.Graph{Nodes: []review.GraphNode{}, Edges: []review.GraphEdge{}, Limitations: []string{}, Sha256: prepared.Input.Graph.Sha256}
		ref, err := b.Content.PutJSONContext(ctx, BundlePreparedBatch{2, "ReviewPreparedBatch", b.Manifest.Entries["document"].Sha256, prepared})
		if err != nil {
			return err
		}
		p.Prepared.Batches = append(p.Prepared.Batches, ref)
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = runstore.AtomicJSONContext(ctx, filepath.Join(b.Directory, "plan.json"), p); err != nil {
		return err
	}
	raw, err := runstore.ReadPrivateContext(ctx, filepath.Join(b.Directory, "plan.json"), runstore.MaximumDocumentBytes)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	ref, err := b.Content.PutContext(ctx, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	semantic, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	b.Manifest.Entries["plan"] = ref
	b.Manifest.PlanHash = review.Hash("review-plan-v2\n" + string(semantic))
	b.Manifest.PlanFileSha256 = ref.Sha256
	b.Manifest.RunID, b.Manifest.PassID = plan.RunID, plan.PassID
	b.Manifest.SelectionVersion = plan.Document.SelectionVersion
	b.Manifest.Status = "planned"
	return b.SaveManifestContext(ctx)
}

// LoadPlan uses a background context for callers without cancellation support.
func (b *BundleStore) LoadPlan() (Plan, error) {
	return b.LoadPlanContext(context.Background())
}

// LoadPlanContext validates saved plan metadata and resolves its content references.
func (b *BundleStore) LoadPlanContext(ctx context.Context) (Plan, error) {
	var plan Plan
	if err := ctx.Err(); err != nil {
		return plan, err
	}
	ref, ok := b.Manifest.Entries["plan"]
	if !ok {
		return plan, errors.New("bundle plan is missing")
	}
	var stored BundlePlan
	if err := b.Content.DecodeContext(ctx, ref, &stored); err != nil {
		return plan, err
	}
	if err := ctx.Err(); err != nil {
		return plan, err
	}
	raw, err := runstore.ReadPrivateContext(ctx, filepath.Join(b.Directory, "plan.json"), runstore.MaximumDocumentBytes)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return plan, err
	}
	if err != nil || review.Hash(string(raw)) != b.Manifest.PlanFileSha256 || ref.Sha256 != b.Manifest.PlanFileSha256 {
		return plan, errors.New("saved physical bundle plan changed")
	}
	semantic, err := json.Marshal(stored)
	if err != nil || review.Hash("review-plan-v2\n"+string(semantic)) != b.Manifest.PlanHash || stored.SchemaVersion != 2 || stored.Kind != "ReviewPlan" || stored.Compatibility != Contract() || stored.RunID != b.Manifest.RunID || stored.PassID != b.Manifest.PassID || stored.DeadlineSeconds != b.Manifest.DeadlineSeconds || stored.DocumentRef.Sha256 != b.Manifest.Entries["document"].Sha256 {
		return plan, errors.New("saved bundle plan identity is invalid")
	}
	var document Document
	if err = b.Content.DecodeContext(ctx, stored.DocumentRef, &document); err != nil {
		return plan, err
	}
	if err = ctx.Err(); err != nil {
		return plan, err
	}
	if document.Kind != "ReviewDocument" || document.SchemaVersion != 1 || document.Compatibility != Contract() || document.Document.BaseSha != b.Manifest.BaseSha || document.Document.StartSha != b.Manifest.StartSha || document.Document.HeadSha != b.Manifest.HeadSha || document.Document.SelectionVersion != b.Manifest.SelectionVersion {
		return plan, errors.New("saved shared document belongs to a different source")
	}
	b.document = document.Document
	var stage *StaticStage
	if _, ok := b.Manifest.Entries["snapshot"]; ok {
		snapshot, err := b.SnapshotContext(ctx)
		if err != nil {
			return plan, err
		}
		if snapshot.Snapshot.BaseSha != b.Manifest.BaseSha || snapshot.Snapshot.StartSha != b.Manifest.StartSha || snapshot.Snapshot.HeadSha != b.Manifest.HeadSha || snapshot.Snapshot.ManifestSha256 != document.Document.ManifestSha256 {
			return plan, errors.New("shared document does not match its source snapshot")
		}
		stage, err = b.staticStageForSource(ctx, snapshot.Snapshot)
		if err != nil {
			return plan, err
		}
	} else if b.hasStaticStage() {
		return plan, errors.New("saved static decision has no source snapshot")
	}
	if stage != nil {
		if !stage.AIAllowed() || b.Manifest.AIInvocationSHA256 == "" || stored.StaticRef == nil || !sameBundleRef(*stored.StaticRef, b.Manifest.Entries["static"]) {
			return plan, errors.New("saved plan does not match its static decision")
		}
	} else if stored.StaticRef != nil {
		return plan, errors.New("saved plan has no matching static artifact")
	}
	prepared := review.PreparedPlan{Version: stored.Prepared.Version, Purpose: stored.Prepared.Purpose, GraphSha256: stored.Prepared.GraphSha256, Limitations: stored.Prepared.Limitations, IsComplete: stored.Prepared.IsComplete, GraphPreflight: stored.Prepared.GraphPreflight, SplitReason: stored.Prepared.SplitReason, Batches: []review.PreparedBatch{}}
	for _, ref := range stored.Prepared.Batches {
		batch, err := b.ReadPreparedContext(ctx, ref)
		if err != nil {
			return plan, err
		}
		prepared.Batches = append(prepared.Batches, batch)
	}
	plan = Plan{Kind: "ReviewPlan", Producer: stored.Producer, Compatibility: stored.Compatibility, RunID: stored.RunID, PassID: stored.PassID, Document: b.document, Route: stored.Route, Prepared: prepared, DeadlineSeconds: stored.DeadlineSeconds, bundle: b}
	plan.AttachStaticStage(stage)
	return plan, plan.ValidateContext(ctx)
}

// RecoverPlanMetadata uses a background context for callers without cancellation support.
func (b *BundleStore) RecoverPlanMetadata() (bool, error) {
	return b.RecoverPlanMetadataContext(context.Background())
}

// RecoverPlanMetadataContext restores plan metadata from the manifest when standalone metadata is unavailable.
func (b *BundleStore) RecoverPlanMetadataContext(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if _, ok := b.Manifest.Entries["plan"]; ok {
		return true, nil
	}
	raw, err := runstore.ReadPrivateContext(ctx, filepath.Join(b.Directory, "plan.json"), runstore.MaximumDocumentBytes)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var stored BundlePlan
	if json.Unmarshal(raw, &stored) != nil || stored.SchemaVersion != 2 || stored.Kind != "ReviewPlan" || stored.DocumentRef.Sha256 != b.Manifest.Entries["document"].Sha256 || stored.RunID != b.Manifest.RunID || stored.PassID != b.Manifest.PassID {
		return false, errors.New("uncommitted physical plan does not match its invocation")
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
	b.Manifest.Entries["plan"] = ref
	b.Manifest.PlanHash = review.Hash("review-plan-v2\n" + string(semantic))
	b.Manifest.PlanFileSha256 = ref.Sha256
	if _, err = b.LoadPlanContext(ctx); err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	return true, b.SaveManifestContext(ctx)
}

// SaveResult stores the execution result so later commands do not need to rerun inference.
func (b *BundleStore) SaveResult(result Result) error {
	result.Producer = b.Manifest.Producer
	ref, err := b.Content.PutJSON(result)
	if err != nil {
		return err
	}
	b.Manifest.Entries["result"] = ref
	b.Manifest.Status = result.Status
	return b.SaveManifest()
}

// Each collection is encoded separately to avoid a full document-sized JSON buffer.
func (b *BundleStore) putDocumentContext(ctx context.Context, document Document) (runstore.ContentRef, error) {
	reader, writer := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := writeDocument(contextDocumentWriter{ctx, writer}, document)
		_ = writer.CloseWithError(err)
		done <- err
	}()
	ref, err := b.Content.PutContext(ctx, reader)
	_ = reader.CloseWithError(err)
	producerErr := <-done
	if err == nil {
		err = producerErr
	}
	return ref, err
}

type contextDocumentWriter struct {
	ctx    context.Context
	writer io.Writer
}

func (w contextDocumentWriter) Write(raw []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.writer.Write(raw)
}

func writeDocument(writer io.Writer, document Document) error {
	encoder := json.NewEncoder(writer)
	write := func(value string) error { _, err := io.WriteString(writer, value); return err }
	if err := write(`{"schemaVersion":1,"kind":"ReviewDocument","producer":`); err != nil {
		return err
	}
	if err := encoder.Encode(document.Producer); err != nil {
		return err
	}
	if err := write(`,"compatibility":`); err != nil {
		return err
	}
	if err := encoder.Encode(document.Compatibility); err != nil {
		return err
	}
	if err := write(`,"task":null,"document":`); err != nil {
		return err
	}
	d := document.Document
	graph, blocks, dependencies, declarations := d.Graph, d.Blocks, d.DependencyContext, d.DeclarationContext
	d.Graph = review.Graph{}
	d.Blocks = nil
	d.DependencyContext = nil
	d.DeclarationContext = nil
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err = json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	for _, name := range []string{"graph", "blocks", "dependencyContext", "declarationContext"} {
		delete(fields, name)
	}
	raw, err = json.Marshal(fields)
	if err != nil {
		return err
	}
	if _, err = writer.Write(raw[:len(raw)-1]); err != nil {
		return err
	}
	if err = write(`,"graph":{"sha256":`); err != nil {
		return err
	}
	if err = encoder.Encode(graph.Sha256); err != nil {
		return err
	}
	if err = write(`,"limitations":`); err != nil {
		return err
	}
	if err = encoder.Encode(graph.Limitations); err != nil {
		return err
	}
	if err = write(`,"nodes":`); err != nil {
		return err
	}
	if err = writeArray(writer, graph.Nodes); err != nil {
		return err
	}
	if err = write(`,"edges":`); err != nil {
		return err
	}
	if err = writeArray(writer, graph.Edges); err != nil {
		return err
	}
	if err = write(`},"blocks":`); err != nil {
		return err
	}
	if err = writeArray(writer, blocks); err != nil {
		return err
	}
	if err = write(`,"dependencyContext":`); err != nil {
		return err
	}
	if err = writeArray(writer, dependencies); err != nil {
		return err
	}
	if err = write(`,"declarationContext":`); err != nil {
		return err
	}
	if err = writeArray(writer, declarations); err != nil {
		return err
	}
	return write("}}\n")
}

func writeArray[T any](writer io.Writer, values []T) error {
	if values == nil {
		_, err := io.WriteString(writer, "null")
		return err
	}
	if _, err := io.WriteString(writer, "["); err != nil {
		return err
	}
	encoder := json.NewEncoder(writer)
	for i, value := range values {
		if i > 0 {
			if _, err := io.WriteString(writer, ","); err != nil {
				return err
			}
		}
		if err := encoder.Encode(value); err != nil {
			return err
		}
	}
	_, err := io.WriteString(writer, "]")
	return err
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
	ref, ok := b.Manifest.Entries["plan"]
	if !ok {
		return nil, fmt.Errorf("bundle plan is missing")
	}
	return b.Content.BytesContext(ctx, ref)
}
