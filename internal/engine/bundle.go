package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

const bundlePreparedBatchKind = "ReviewPreparedBatch"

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
	raw, err := runstore.ReadPrivate(filepath.Join(directory, BundleManifestFile), runstore.MaximumDocumentBytes)
	if errors.Is(err, os.ErrNotExist) {
		b.Manifest = ArtifactBundle{
			SchemaVersion: ReviewArtifactBundleVersion, Kind: bundleKind, Producer: Identity(), Compatibility: Contract(),
			InvocationSha256: invocation, RunID: UUID(), PassID: UUID(), SelectionVersion: review.CurrentSelectionVersion,
			Entries: map[string]runstore.ContentRef{}, Status: "prepared", StartedAt: time.Now().UTC(),
			DeadlineSeconds: policy.DeadlineSeconds, ResourcePolicy: policy,
		}
	} else {
		if err != nil {
			return nil, err
		}
		if json.Unmarshal(raw, &b.Manifest) != nil || !validBundleManifest(b.Manifest) {
			return nil, errors.New("saved bundle contract is invalid")
		}
		if invocation != "" && (b.Manifest.InvocationSha256 != invocation || b.Manifest.ResourcePolicy != policy) {
			return nil, errors.New("saved bundle belongs to a different invocation or resource policy")
		}
		policy = b.Manifest.ResourcePolicy
	}
	if policy.DeadlineSeconds < 1 || policy.DeadlineSeconds > 86400 ||
		policy.MaximumPartBytes != runstore.MaximumContentPartBytes || b.Manifest.DeadlineSeconds != policy.DeadlineSeconds {
		return nil, errors.New("bundle resource policy is invalid")
	}
	b.Content, err = runstore.NewContentStoreWithLimits(directory, runstore.ContentLimits{
		MaximumUniqueBytes: policy.MaximumUniqueBytes, MaximumParts: policy.MaximumParts,
	})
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
	return runstore.AtomicJSONContext(ctx, filepath.Join(b.Directory, BundleManifestFile), b.Manifest)
}

// SaveInvocationManifestContext keeps the in-memory identity on the last saved manifest if a write fails.
func (b *BundleStore) SaveInvocationManifestContext(ctx context.Context, manifest ArtifactBundle) error {
	if err := runstore.AtomicJSONContext(ctx, filepath.Join(b.Directory, BundleManifestFile), manifest); err != nil {
		return err
	}
	b.Manifest = manifest
	return nil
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
	b.Manifest.Entries[EntrySnapshot] = ref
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
	ref, ok := b.Manifest.Entries[EntrySnapshot]
	if !ok {
		return snapshot, errors.New("bundle source snapshot is missing")
	}
	if err := b.Content.DecodeContext(ctx, ref, &snapshot); err != nil {
		return snapshot, err
	}
	if snapshot.Kind != SnapshotKind || snapshot.SchemaVersion != 1 || snapshot.Compatibility != Contract() {
		return snapshot, errors.New("bundle source snapshot contract is invalid")
	}
	return snapshot, review.ValidateSnapshotContext(ctx, snapshot.Snapshot)
}

// SaveStaticStageContext commits both content references together, before a provider can be selected.
func (b *BundleStore) SaveStaticStageContext(ctx context.Context, snapshot Snapshot, stage *StaticStage, repository string) error {
	if stage == nil || (stage.Mode != ModeStatic && stage.Mode != ModeAll) || b.Manifest.InvocationSha256 != "" {
		return errors.New("bundle cannot replace its saved static invocation")
	}
	if snapshot.Kind != SnapshotKind || snapshot.SchemaVersion != 1 || snapshot.Compatibility != Contract() {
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
	b.Manifest.Entries[EntrySnapshot], b.Manifest.Entries[EntryStatic] = snapshotRef, stageRef
	b.Manifest.BaseSha, b.Manifest.StartSha, b.Manifest.HeadSha = source.BaseSha, source.StartSha, source.HeadSha
	b.Manifest.Mode, b.Manifest.StaticDigest = stage.Mode, stage.Digest
	b.Manifest.RepositorySHA256 = review.Hash(repository)
	b.Manifest.InvocationSha256 = review.Hash(string(b.StaticInvocationBytes()))
	return b.SaveManifestContext(ctx)
}

func (b *BundleStore) hasStaticStage() bool {
	_, hasRef := b.Manifest.Entries[EntryStatic]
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
	ref, ok := m.Entries[EntryStatic]
	validInvocation := m.InvocationSha256 == b.legacyStaticInvocationHash()
	if m.AIInvocationSHA256 == "" {
		validInvocation = validInvocation || m.InvocationSha256 == review.Hash(string(b.StaticInvocationBytes()))
	} else {
		validInvocation = m.Mode == ModeAll && (validInvocation || m.InvocationSha256 == m.AIInvocationSHA256)
	}
	if !ok || m.Mode != ModeStatic && m.Mode != ModeAll || m.RepositorySHA256 == "" ||
		m.StaticDigest == "" || !validInvocation ||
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
	ref, ok := b.Manifest.Entries[EntryDocument]
	if !ok {
		return document, errors.New("shared document is missing")
	}
	if err := b.Content.DecodeContext(ctx, ref, &document); err != nil {
		return document, err
	}
	if err := ctx.Err(); err != nil {
		return document, err
	}
	if !matchesSharedDocument(b, document) {
		return document, errors.New("shared document identity is invalid")
	}
	return document, nil
}

func matchesSharedDocument(b *BundleStore, document Document) bool {
	compatible := document.Kind == DocumentKind && document.SchemaVersion == 1 &&
		document.Compatibility == Contract()
	matchesSource := document.Document.BaseSha == b.Manifest.BaseSha &&
		document.Document.StartSha == b.Manifest.StartSha && document.Document.HeadSha == b.Manifest.HeadSha
	return compatible && matchesSource && document.Document.SelectionVersion == b.Manifest.SelectionVersion
}

// PackPrepared moves prepared batch content into the bundle to avoid repeated inline storage.
func (b *BundleStore) PackPrepared(prepared review.PreparedBatch) (runstore.ContentRef, error) {
	return b.Content.PutJSON(packPreparedBatch(b, prepared))
}

func packPreparedBatch(b *BundleStore, prepared review.PreparedBatch) BundlePreparedBatch {
	prepared.Input.Graph = review.Graph{
		Nodes:       []review.GraphNode{},
		Edges:       []review.GraphEdge{},
		Limitations: []string{},
		Sha256:      prepared.Input.Graph.Sha256,
	}
	return BundlePreparedBatch{2, bundlePreparedBatchKind, b.Manifest.Entries[EntryDocument].Sha256, prepared}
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
	d := b.document
	if !preparedBatchMatchesDocument(stored, d, b.Manifest.Entries[EntryDocument].Sha256) {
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

func preparedBatchMatchesDocument(stored BundlePreparedBatch, document review.Document, documentSha256 string) bool {
	compatible := stored.SchemaVersion == 2 && stored.Kind == bundlePreparedBatchKind &&
		stored.DocumentSha256 == documentSha256
	input := stored.Batch.Input
	graph := input.Graph
	graphIsShared := len(graph.Nodes) == 0 && len(graph.Edges) == 0 && len(graph.Limitations) == 0
	graphMatches := graph.Sha256 == document.Graph.Sha256 && input.Batch.GraphSha256 == document.Graph.Sha256
	sourceMatches := input.BaseSha == document.BaseSha && input.StartSha == document.StartSha &&
		input.HeadSha == document.HeadSha && input.ManifestSha256 == document.ManifestSha256
	return compatible && graphIsShared && graphMatches && sourceMatches
}

// SaveResult stores the execution result so later commands do not need to rerun inference.
func (b *BundleStore) SaveResult(result Result, stage *StaticStage) error {
	result.Producer = b.Manifest.Producer
	ref, err := b.Content.PutJSON(result)
	if err != nil {
		return err
	}
	b.Manifest.Entries[EntryResult] = ref
	b.Manifest.Status = ReviewStatus(stage, result.Status, "")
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
