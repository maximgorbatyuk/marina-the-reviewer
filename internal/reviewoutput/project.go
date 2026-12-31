package reviewoutput

import (
	"encoding/json"
	"math"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func pointer[T any](value T) *T { return &value }

func optionalText[T ~string](value T) *string {
	if value == "" {
		return nil
	}
	return pointer(string(value))
}

func array[T any](values []T) []T {
	if values == nil {
		return []T{}
	}
	return values
}

func project[S, T any](values []S, mapItem func(S) T) []T {
	mapped := make([]T, len(values))
	for i, value := range values {
		mapped[i] = mapItem(value)
	}
	return mapped
}

func staticMetadata(r staticanalysis.Result) *StaticMetadata {
	meta := &StaticMetadata{
		Status: r.Status, Reason: optionalText(r.Reason), PolicyApplied: r.PolicyApplied,
		PolicySha256: optionalText(r.PolicySha256), Analyzers: array(r.Analyzers), CheckedFiles: r.CheckedFiles,
		Coverage: project(r.Coverage, func(f staticanalysis.FileCoverage) FileCoverage {
			rules := project(f.Rules, func(rule staticanalysis.RuleCoverage) RuleCoverage {
				return RuleCoverage{rule.RuleID, rule.Status, optionalText(rule.Reason), rule.EvidenceLimited, rule.Limitations}
			})
			return FileCoverage{f.Path, optionalText(f.Language), f.Status, optionalText(f.Reason), rules}
		}),
	}
	if p := r.Policy; p != nil {
		meta.Policy = &Policy{p.Rules, p.MinDuplicateStringLength, p.AllowedMagicNumbers,
			p.IncludeGenerated, p.IncludeVendor, array(p.ExcludePathPrefixes)}
	}
	if c := r.Context; c != nil {
		missing := project(c.Missing, func(g review.StaticContextGap) ContextGap {
			return ContextGap{g.Revision, optionalText(g.Path), g.Reason}
		})
		meta.Context = &StaticContext{array(c.Sources), missing, array(c.ProjectMarkers), c.ManifestSha256}
	}
	return meta
}

func aiMetadata(r engine.Result) *AIMetadata {
	b := r.Result
	meta := &AIMetadata{
		Compatibility: r.Compatibility, RunID: optionalText(r.RunID), PassID: optionalText(r.PassID), Status: r.Status,
		Attempts: project(r.Attempts, func(a engine.Attempt) Attempt {
			return Attempt{
				WorkID: a.WorkID, Role: a.Role, Provider: a.Provider, Model: a.Model, Phase: a.Phase,
				Number: a.Number, StartedAt: a.StartedAt, ElapsedMilliseconds: a.ElapsedMilliseconds,
				Code: a.Code, FinishReason: optionalText(a.FinishReason), Usage: a.Usage,
				Channel: optionalText(a.Channel), InputSha256: a.InputSha256, ParentWorkID: optionalText(a.ParentWorkID),
			}
		}),
		Result: Aggregate{
			Strengths: array(b.Strengths), Limitations: array(b.Limitations), IsComplete: b.IsComplete,
			CheckedBlockIDs: array(b.CheckedBlockIDs), UnconfirmedDependencies: array(b.UnconfirmedDependencies),
			RejectedItemCount: b.RejectedItemCount, ValidationPolicyVersion: b.ValidationPolicyVersion,
			ModelOutputSha256: b.ModelOutputSha256, Claims: array(b.Claims),
			EvidenceCorrections: array(b.EvidenceCorrections), DependencyRejections: array(b.DependencyRejections),
			FindingWitnesses: project(b.FindingWitnesses, func(w review.FindingWitness) review.FindingWitness {
				w.Anchors = array(w.Anchors)
				return w
			}),
			DuplicateRejections: project(b.DuplicateRejections, func(d review.DuplicateRejection) review.DuplicateRejection {
				d.SharedBaseAnchors = array(d.SharedBaseAnchors)
				return d
			}),
			Candidates: project(b.Candidates, func(c review.CandidateDecision) Candidate {
				return Candidate{c.ReviewClusterID, c.ResultKind, c.ItemIndex, c.Output, c.FilePath, c.Fingerprint, c.State,
					optionalText(c.ReasonCode), optionalText(c.Reason)}
			}),
		},
	}
	return meta
}

func staticFinding(f staticanalysis.Finding) Finding {
	result := Finding{
		Source: "static", RuleID: optionalText(f.RuleID), Language: optionalText(f.Language),
		Message: optionalText(f.Message), Evidence: []Evidence{},
	}
	switch f.Severity {
	case staticanalysis.Info, staticanalysis.Warning, staticanalysis.Error, staticanalysis.Critical:
		result.Severity = optionalText(f.Severity)
	}
	if decision := f.Publication; decision != nil {
		result.Review = &Review{
			InlineEligible:          pointer(decision.InlineEligible),
			InlineSuppressionReason: optionalText(decision.SuppressionReason),
		}
	}
	path, span := optionalText(f.Path), staticRange(f.Range)
	if path != nil || span != nil || len(f.Related) != 0 {
		result.Location = &Location{Path: path, Head: position("head", path, span),
			Related: project(f.Related, func(r staticanalysis.RelatedLocation) Position {
				return Position{optionalText("head"), optionalText(r.Path), staticRange(r.Range)}
			})}
	}
	if f.Symbol != "" || f.DeclaringType != "" || f.SymbolRange != nil {
		result.Symbol = &Symbol{Name: optionalText(f.Symbol), DeclaringType: optionalText(f.DeclaringType)}
		if f.SymbolRange != nil {
			result.Symbol.Range = staticRange(*f.SymbolRange)
		}
	}
	if f.Base != nil || f.Head != nil || f.Delta != nil || f.Threshold != nil {
		result.Measurement = &Measurement{Base: f.Base, Head: f.Head, Delta: f.Delta}
		if f.Threshold != nil {
			result.Measurement.Threshold = &Threshold{optionalText(f.Threshold.Kind), pointer(f.Threshold.Value)}
		}
	}
	return result
}

func aiFinding(f review.Finding, paths map[string]blockPaths) Finding {
	result := Finding{
		Source: "ai", ID: optionalText(f.ID), RuleID: optionalText(f.RuleID),
		Language: optionalText(staticanalysis.DetectLanguage(f.FilePath)), Title: optionalText(f.Title),
		Message: optionalText(f.Message), Fingerprint: optionalText(f.Fingerprint),
		Review: &Review{
			RunID: optionalText(f.ReviewRunID), PassID: optionalText(f.ReviewPassID), ChunkID: optionalText(f.ReviewChunkID),
			InlineSuppressionReason: f.InlineSuppressionReason, Purpose: pointer(f.Purpose),
			InlineEligible: pointer(f.InlinePosition != nil && f.InlineSuppressionReason == nil),
		},
		Evidence: acceptedEvidence(f.Evidence, paths),
	}
	switch f.Severity {
	case 1:
		result.Severity = optionalText("warning")
	case 2:
		result.Severity = optionalText("error")
	case 3:
		result.Severity = optionalText("critical")
	}
	if f.Confidence >= 0 && f.Confidence <= 1 {
		result.Confidence = pointer(f.Confidence)
	}
	path := optionalText(f.FilePath)
	var basePath, headPath *string
	if p := f.InlinePosition; p != nil {
		basePath, headPath = optionalText(p.OldPath), optionalText(p.NewPath)
	} else {
		if f.OldLine != nil && f.NewLine == nil {
			basePath = path
		}
		if f.NewLine != nil && f.OldLine == nil {
			headPath = path
		}
	}
	base := position("base", basePath, lineRange(f.OldLine))
	head := position("head", headPath, lineRange(f.NewLine))
	if path != nil || base != nil || head != nil {
		result.Location = &Location{Path: path, Base: base, Head: head, Related: []Position{}}
	}
	return result
}

func staticRange(r staticanalysis.Range) *Range {
	if r == (staticanalysis.Range{}) {
		return nil
	}
	return &Range{coordinate(r.StartLine), coordinate(r.StartColumn), coordinate(r.EndLine), coordinate(r.EndColumn)}
}

func coordinate(value int) *int {
	if value < 1 {
		return nil
	}
	return pointer(value)
}

func lineRange(line *int) *Range {
	if line == nil || *line < 1 {
		return nil
	}
	return &Range{StartLine: line}
}

func position(revision string, path *string, span *Range) *Position {
	if path == nil && span == nil {
		return nil
	}
	return &Position{Revision: optionalText(revision), Path: path, Range: span}
}

type blockPaths struct{ base, head *string }

func evidencePaths(plan *engine.Plan) map[string]blockPaths {
	paths := map[string]blockPaths{}
	if plan == nil {
		return paths
	}
	add := func(blocks []review.Block) {
		for _, block := range blocks {
			var p blockPaths
			if block.Base != nil {
				p.base = optionalText(block.Base.Path)
			}
			if block.Head != nil {
				p.head = optionalText(block.Head.Path)
			}
			paths[block.ID] = p
		}
	}
	add(plan.Document.Blocks)
	for _, batch := range plan.Prepared.Batches {
		add(batch.Input.Batch.Blocks)
	}
	return paths
}

func acceptedEvidence(raw string, paths map[string]blockPaths) []Evidence {
	var approved []review.Evidence
	if json.Unmarshal([]byte(raw), &approved) != nil {
		return []Evidence{}
	}
	return project(approved, func(e review.Evidence) Evidence {
		var revision string
		var path *string
		switch e.Revision {
		case "base":
			revision, path = "base", paths[e.BlockID].base
		case "head":
			revision, path = "head", paths[e.BlockID].head
		}
		var span *Range
		if e.StartLine > 0 || e.EndLine > 0 && e.EndLine < math.MaxInt {
			span = &Range{StartLine: coordinate(e.StartLine)}
			if e.EndLine > 0 && e.EndLine < math.MaxInt {
				span.EndLine = pointer(e.EndLine + 1)
			}
		}
		quote := optionalText(e.Quote)
		if strings.Contains(e.Quote, "[REDACTED]") {
			quote = nil
		}
		p := position(revision, path, span)
		if p == nil && revision != "" {
			p = &Position{Revision: optionalText(revision)}
		}
		return Evidence{optionalText(e.BlockID), quote, p}
	})
}
