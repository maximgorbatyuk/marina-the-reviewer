package cli

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func (w nativeWorkflow) validate(ctx context.Context) int {
	a := w.args
	raw, e := w.read(a.input)
	if e != nil {
		return w.fail(e, 5)
	}
	var shared json.RawMessage
	if a.document != "" {
		shared, e = w.read(a.document)
		if e != nil {
			return w.fail(e, 5)
		}
	}
	batch, e := review.ImportPreparedBatch(raw, shared)
	if e != nil {
		return w.fail(e, 5)
	}
	model, e := w.read(a.modelOutput)
	if e != nil {
		return w.fail(e, 5)
	}
	model, e = unwrapModel(model)
	if e != nil {
		return w.fail(e, 5)
	}
	identity := review.Identity{RunID: a.runID, PassID: a.passID, ClusterID: a.clusterID, PolicyVersion: 2}
	result, e := review.Validate(batch, model, identity)
	if e != nil {
		return w.fail(e, 5)
	}
	var value any = result
	if a.format == formatNative {
		status := statusComplete
		if !result.IsComplete {
			status = statusPartial
		}
		value = engine.Result{
			SchemaVersion: 1, Kind: "ReviewResult", Producer: engine.Identity(), Compatibility: engine.Contract(),
			RunID: a.runID, PassID: a.passID, Status: status, Result: result, Attempts: []engine.Attempt{},
		}
	}
	return w.publish(ctx, value)
}

func (w nativeWorkflow) importDocument(ctx context.Context) int {
	a := w.args
	raw, e := w.read(a.input)
	if e != nil {
		return w.fail(e, 5)
	}
	if artifact, ok, e := importArtifact(raw); e != nil {
		return w.fail(e, 5)
	} else if ok {
		return w.publish(ctx, artifact)
	}
	value, e := w.importPreparedDocument(raw)
	if e != nil {
		return w.fail(e, 5)
	}
	return w.publish(ctx, value)
}

func (w nativeWorkflow) importPreparedDocument(raw json.RawMessage) (engine.Document, error) {
	var shared json.RawMessage
	var e error
	if w.args.document != "" {
		shared, e = w.read(w.args.document)
		if e != nil {
			return engine.Document{}, e
		}
	}
	raw, shared = importPreparedInputs(raw, shared)
	prepared, err := importPreparedPlan(raw, shared)
	if err != nil {
		return engine.Document{}, err
	}
	doc, task, err := documentFromPrepared(prepared)
	if err != nil {
		return engine.Document{}, err
	}
	return engine.Document{
		SchemaVersion: 1, Kind: kindReviewDocument, Producer: engine.Identity(),
		Compatibility: engine.Contract(), Document: doc, Task: task,
	}, nil
}

func importPreparedPlan(raw, shared json.RawMessage) (review.PreparedPlan, error) {
	prepared, err := review.ImportPreparedPlan(raw, shared)
	if err == nil && prepared.Batches != nil {
		return prepared, nil
	}
	batch, err := review.ImportPreparedBatch(raw, shared)
	if err != nil {
		return review.PreparedPlan{}, err
	}
	return review.PreparedPlan{
		Version: 3, Purpose: review.ArchitectureReview, GraphSha256: batch.Input.Graph.Sha256,
		Batches: []review.PreparedBatch{batch}, Limitations: batch.Input.Limitations,
		IsComplete: batch.Input.Batch.IsWholeReview,
	}, nil
}

func importPreparedInputs(raw, shared json.RawMessage) (json.RawMessage, json.RawMessage) {
	var bundle struct{ Batch, Plan, Document json.RawMessage }
	if json.Unmarshal(raw, &bundle) != nil || len(bundle.Document) == 0 {
		return raw, shared
	}
	if len(bundle.Batch) > 0 {
		return bundle.Batch, bundle.Document
	}
	if len(bundle.Plan) > 0 {
		return bundle.Plan, bundle.Document
	}
	return raw, bundle.Document
}

func (w nativeWorkflow) exportDocument(ctx context.Context) int {
	a := w.args
	raw, e := w.read(a.input)
	if e != nil {
		return w.fail(e, 5)
	}
	value, e := exportNative(raw, a.batchIndex)
	if e != nil {
		return w.fail(e, 5)
	}
	return w.publish(ctx, value)
}

func documentFromPrepared(p review.PreparedPlan) (review.Document, json.RawMessage, error) {
	if len(p.Batches) == 0 {
		return review.Document{}, nil, errors.New("prepared review has no source batches")
	}
	b := p.Batches[0].Input
	d := review.Document{
		Version: 3, ManifestSha256: b.ManifestSha256, BaseSha: b.BaseSha, StartSha: b.StartSha, HeadSha: b.HeadSha,
		Graph: b.Graph, Blocks: []review.Block{}, Coverage: review.Coverage{IsComplete: p.IsComplete},
		Limitations: p.Limitations,
	}
	seen := map[string]bool{}
	for _, batch := range p.Batches {
		if batch.Input.Graph.Sha256 != d.Graph.Sha256 || batch.Input.ManifestSha256 != d.ManifestSha256 {
			return d, nil, errors.New("prepared batches have different source identities")
		}
		for _, block := range batch.Input.Batch.Blocks {
			if seen[block.ID] {
				return d, nil, errors.New("prepared batches contain duplicate block IDs")
			}
			seen[block.ID] = true
			d.Blocks = append(d.Blocks, block)
		}
	}
	return d, b.Task, nil
}
