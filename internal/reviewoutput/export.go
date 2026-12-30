package reviewoutput

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

// ExportAI reconstructs the external batch result from the public AI stage.
func (r Result) ExportAI() (review.BatchResult, error) {
	if r.AI == nil {
		return review.BatchResult{}, errors.New("review has no AI result to export")
	}
	if r.Mode != engine.ModeAI && r.Mode != engine.ModeAll {
		return review.BatchResult{}, errors.New("review mode cannot produce an AI result")
	}
	if r.AI.Compatibility != engine.Contract() {
		return review.BatchResult{}, errors.New("AI result uses an unsupported compatibility contract")
	}
	b := r.AI.Result
	if r.AIFindings == nil || b.Strengths == nil || b.CheckedBlockIDs == nil {
		return review.BatchResult{}, errors.New("AI result is missing its findings, strengths or checked blocks array")
	}
	findings := make([]review.Finding, len(r.AIFindings))
	for i, f := range r.AIFindings {
		mapped, err := exportFinding(f, *r.AI)
		if err != nil {
			return review.BatchResult{}, fmt.Errorf("AI finding %d cannot be exported: %w", i+1, err)
		}
		findings[i] = mapped
	}
	return review.BatchResult{
		Findings: findings, Strengths: b.Strengths, Limitations: b.Limitations, IsComplete: b.IsComplete,
		CheckedBlockIDs: b.CheckedBlockIDs, UnconfirmedDependencies: b.UnconfirmedDependencies,
		RejectedItemCount: b.RejectedItemCount, ValidationPolicyVersion: b.ValidationPolicyVersion,
		ModelOutputSha256: b.ModelOutputSha256, Claims: b.Claims, EvidenceCorrections: b.EvidenceCorrections,
		DependencyRejections: b.DependencyRejections, FindingWitnesses: b.FindingWitnesses,
		DuplicateRejections: b.DuplicateRejections,
		Candidates: project(b.Candidates, func(c Candidate) review.CandidateDecision {
			return review.CandidateDecision{
				ReviewClusterID: c.ReviewClusterID, ResultKind: c.ResultKind, ItemIndex: c.ItemIndex,
				Output: c.Output, FilePath: c.FilePath, Fingerprint: c.Fingerprint, State: c.State,
				ReasonCode: value(c.ReasonCode), Reason: value(c.Reason),
			}
		}),
	}, nil
}

func exportFinding(f Finding, ai AIMetadata) (review.Finding, error) {
	if f.Source != "ai" || f.Review == nil || f.Location == nil {
		return review.Finding{}, errors.New("source, review identity or location is missing")
	}
	meta, location := f.Review, f.Location
	run, pass := value(meta.RunID), value(meta.PassID)
	if run == "" {
		run = value(ai.RunID)
	}
	if pass == "" {
		pass = value(ai.PassID)
	}
	if run == "" || pass == "" || value(meta.ChunkID) == "" || meta.Purpose == nil || meta.InlineEligible == nil {
		return review.Finding{}, errors.New("run, pass, work identity, purpose or inline eligibility is missing")
	}
	if ai.RunID != nil && run != *ai.RunID || ai.PassID != nil && pass != *ai.PassID {
		return review.Finding{}, errors.New("finding identity disagrees with the AI stage")
	}
	severity := map[string]int{"warning": 1, "error": 2, "critical": 3}[value(f.Severity)]
	if severity == 0 || f.Confidence == nil || *f.Confidence < 0 || *f.Confidence > 1 {
		return review.Finding{}, errors.New("severity or confidence cannot be represented")
	}
	if value(f.ID) == "" || value(f.RuleID) == "" || value(f.Title) == "" || value(f.Message) == "" ||
		value(f.Fingerprint) == "" || value(location.Path) == "" {
		return review.Finding{}, errors.New("id, rule, title, message, fingerprint or file path is missing")
	}
	basePath, oldLine := inlineCoordinates(location.Base)
	headPath, newLine := inlineCoordinates(location.Head)
	var inline *review.Position
	if *meta.InlineEligible || meta.InlineSuppressionReason != nil && basePath != "" && headPath != "" {
		if basePath == "" || headPath == "" || oldLine == nil && newLine == nil {
			return review.Finding{}, errors.New("inline position is incomplete")
		}
		inline = &review.Position{OldPath: basePath, NewPath: headPath, OldLine: oldLine, NewLine: newLine}
	}
	evidence, err := exportEvidence(f.Evidence)
	if err != nil {
		return review.Finding{}, err
	}
	return review.Finding{
		ID: *f.ID, ReviewRunID: run, ReviewPassID: pass, ReviewChunkID: *meta.ChunkID,
		Purpose: *meta.Purpose, RuleID: *f.RuleID, FilePath: *location.Path, OldLine: oldLine, NewLine: newLine,
		Severity: severity, Title: *f.Title, Message: *f.Message, Evidence: evidence, Confidence: *f.Confidence,
		Fingerprint: *f.Fingerprint, InlinePosition: inline, InlineSuppressionReason: meta.InlineSuppressionReason,
	}, nil
}

func exportEvidence(evidence []Evidence) (string, error) {
	if len(evidence) == 0 {
		return "", errors.New("accepted evidence is missing")
	}
	legacy := make([]review.Evidence, len(evidence))
	for i, e := range evidence {
		p := e.Position
		if p == nil || p.Range == nil || value(e.BlockID) == "" || value(e.Quote) == "" ||
			value(p.Revision) != "base" && value(p.Revision) != "head" {
			return "", errors.New("evidence is missing its block, quote or revision range")
		}
		start, end := value(p.Range.StartLine), value(p.Range.EndLine)
		if start < 1 || end <= start {
			return "", errors.New("evidence has no complete line range")
		}
		legacy[i] = review.Evidence{BlockID: *e.BlockID, Revision: *p.Revision, StartLine: start, EndLine: end - 1, Quote: *e.Quote}
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(legacy); err != nil {
		return "", err
	}
	return strings.TrimSuffix(buf.String(), "\n"), nil
}

func inlineCoordinates(position *Position) (string, *int) {
	if position == nil {
		return "", nil
	}
	var line *int
	if position.Range != nil && value(position.Range.StartLine) > 0 {
		line = position.Range.StartLine
	}
	return value(position.Path), line
}

func value[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
