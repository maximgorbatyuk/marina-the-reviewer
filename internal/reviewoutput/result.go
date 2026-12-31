// Package reviewoutput defines the native JSON published by the CLI.
package reviewoutput

import (
	"encoding/json"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/ai"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

// Kind identifies the unversioned native result.
const Kind = "ReviewResult"

// Result projects the completed stages without changing their stored formats.
type Result struct {
	Kind             string            `json:"kind"`
	Mode             engine.ReviewMode `json:"mode"`
	Status           string            `json:"status"`
	Producer         engine.Producer   `json:"producer"`
	Revision         *Revision         `json:"revision"`
	Static           *StaticMetadata   `json:"static"`
	AI               *AIMetadata       `json:"ai"`
	AIReason         *string           `json:"aiReason"`
	StaticFindings   []Finding         `json:"staticFindings"`
	AIFindings       []Finding         `json:"aiFindings"`
	SecurityFindings []Finding         `json:"securityFindings"`
	SecurityCoverage SecurityCoverage  `json:"securityCoverage"`
}

// Revision binds the result to its source snapshot without requiring every digest.
type Revision struct {
	BaseSha        *string `json:"baseSha"`
	StartSha       *string `json:"startSha"`
	HeadSha        *string `json:"headSha"`
	ManifestSha256 *string `json:"manifestSha256"`
}

// SecurityCoverage distinguishes zero checks from unavailable coverage counts.
type SecurityCoverage struct {
	Status       string   `json:"status"`
	Reasons      []string `json:"reasons"`
	CheckedCount *int     `json:"checkedCount"`
	SkippedCount *int     `json:"skippedCount"`
}

// StaticMetadata retains the static report context separately from its findings.
type StaticMetadata struct {
	Status        staticanalysis.Status `json:"status"`
	Reason        *string               `json:"reason"`
	PolicyApplied bool                  `json:"policyApplied"`
	Policy        *Policy               `json:"policy"`
	PolicySha256  *string               `json:"policySha256"`
	Context       *StaticContext        `json:"context"`
	Analyzers     []string              `json:"analyzers"`
	CheckedFiles  int                   `json:"checkedFiles"`
	Coverage      []FileCoverage        `json:"coverage"`
}

// Policy carries the effective settings that produced the static report.
type Policy struct {
	Rules                    map[staticanalysis.Language]map[staticanalysis.RuleID]staticanalysis.RuleSettings `json:"rules"`
	MinDuplicateStringLength map[staticanalysis.Language]int                                                   `json:"minDuplicateStringLength"`
	AllowedMagicNumbers      map[staticanalysis.Language][]string                                              `json:"allowedMagicNumbers"`
	IncludeGenerated         bool                                                                              `json:"includeGenerated"`
	IncludeVendor            bool                                                                              `json:"includeVendor"`
	ExcludePathPrefixes      []string                                                                          `json:"excludePathPrefixes"`
}

// StaticContext records supplemental source and project markers.
type StaticContext struct {
	Sources        []review.StaticContextSource `json:"sources"`
	Missing        []ContextGap                 `json:"missing"`
	ProjectMarkers []review.StaticProjectMarker `json:"projectMarkers"`
	ManifestSha256 string                       `json:"manifestSha256"`
}

// ContextGap identifies unavailable supplemental source on the affected revision.
type ContextGap struct {
	Revision review.Revision `json:"revision"`
	Path     *string         `json:"path"`
	Reason   string          `json:"reason"`
}

// FileCoverage associates local checks and their limits with one file.
type FileCoverage struct {
	Path     string         `json:"path"`
	Language *string        `json:"language"`
	Status   string         `json:"status"`
	Reason   *string        `json:"reason"`
	Rules    []RuleCoverage `json:"rules"`
}

// RuleCoverage explains disabled, limited and completed checks.
type RuleCoverage struct {
	RuleID          staticanalysis.RuleID           `json:"ruleId"`
	Status          string                          `json:"status"`
	Reason          *string                         `json:"reason"`
	EvidenceLimited bool                            `json:"evidenceLimited"`
	Limitations     []staticanalysis.RuleLimitation `json:"limitations,omitempty"`
}

// AIMetadata records the execution independently from the overall review outcome.
type AIMetadata struct {
	Compatibility engine.Compatibility `json:"compatibility"`
	RunID         *string              `json:"runId"`
	PassID        *string              `json:"passId"`
	Status        string               `json:"status"`
	Attempts      []Attempt            `json:"attempts"`
	Result        Aggregate            `json:"result"`
}

// Attempt retains the request timing and provider data for one work item.
type Attempt struct {
	WorkID              string    `json:"workId"`
	Role                string    `json:"role"`
	Provider            string    `json:"provider"`
	Model               string    `json:"model"`
	Phase               string    `json:"phase"`
	Number              int       `json:"number"`
	StartedAt           time.Time `json:"startedAt"`
	ElapsedMilliseconds int64     `json:"elapsedMilliseconds"`
	Code                string    `json:"code"`
	FinishReason        *string   `json:"finishReason"`
	Usage               ai.Usage  `json:"usage"`
	Channel             *string   `json:"channel"`
	InputSha256         string    `json:"inputSha256"`
	ParentWorkID        *string   `json:"parentWorkId"`
}

// Aggregate preserves the AI coverage, strengths and audit with findings at the root.
type Aggregate struct {
	Strengths               []review.Strength            `json:"strengths"`
	Limitations             []string                     `json:"limitations"`
	IsComplete              bool                         `json:"isComplete"`
	CheckedBlockIDs         []string                     `json:"checkedBlockIds"`
	UnconfirmedDependencies []string                     `json:"unconfirmedDependencies"`
	RejectedItemCount       int                          `json:"rejectedItemCount"`
	ValidationPolicyVersion int                          `json:"validationPolicyVersion"`
	ModelOutputSha256       *string                      `json:"modelOutputSha256"`
	Candidates              []Candidate                  `json:"candidates"`
	Claims                  []review.Claim               `json:"claims"`
	EvidenceCorrections     []review.EvidenceCorrection  `json:"evidenceCorrections"`
	DependencyRejections    []review.DependencyRejection `json:"dependencyRejections"`
	FindingWitnesses        []review.FindingWitness      `json:"findingWitnesses"`
	DuplicateRejections     []review.DuplicateRejection  `json:"duplicateRejections"`
}

// Candidate retains an audited model item and the validator decision.
type Candidate struct {
	ReviewClusterID string          `json:"reviewClusterId"`
	ResultKind      string          `json:"resultKind"`
	ItemIndex       int             `json:"itemIndex"`
	Output          json.RawMessage `json:"output"`
	FilePath        *string         `json:"filePath"`
	Fingerprint     *string         `json:"fingerprint"`
	State           string          `json:"state"`
	ReasonCode      *string         `json:"reasonCode"`
	Reason          *string         `json:"reason"`
}

func revision(base, start, head, manifest string) *Revision {
	if base == "" && start == "" && head == "" && manifest == "" {
		return nil
	}
	return &Revision{optionalText(base), optionalText(start), optionalText(head), optionalText(manifest)}
}

// New builds the public document from committed stage data and pinned plan metadata.
func New(status, reason string, stage *engine.StaticStage, result *engine.Result, plan *engine.Plan) Result {
	out := Result{
		Kind: Kind, Mode: engine.ModeAI, Status: status, Producer: engine.Identity(), AIReason: optionalText(reason),
		StaticFindings: []Finding{}, AIFindings: []Finding{}, SecurityFindings: []Finding{},
		SecurityCoverage: SecurityCoverage{Status: "skipped", Reasons: []string{"not_configured"}, CheckedCount: pointer(0)},
	}
	if plan != nil {
		doc := plan.Document
		out.Revision = revision(doc.BaseSha, doc.StartSha, doc.HeadSha, doc.ManifestSha256)
	}
	if stage != nil {
		report := stage.Report
		out.Mode = stage.Mode
		out.Revision = revision(report.BaseSha, report.StartSha, report.HeadSha, report.ManifestSha256)
		out.Static = staticMetadata(report)
		out.StaticFindings = project(report.Findings, staticFinding)
	}
	if result != nil {
		paths := evidencePaths(plan)
		out.AI = aiMetadata(*result)
		out.AIFindings = project(result.Result.Findings, func(f review.Finding) Finding {
			return aiFinding(f, paths)
		})
	}
	return out
}
