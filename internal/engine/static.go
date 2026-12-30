package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

// ErrStaticConfiguration distinguishes invalid local settings from analysis failures.
var ErrStaticConfiguration = errors.New("static analysis configuration")

// ReviewMode identifies which checks a review should run.
type ReviewMode string

// ModeAI, ModeStatic, and ModeAll are the supported combinations of checks.
const (
	ModeAI     ReviewMode = "ai"
	ModeStatic ReviewMode = "static"
	ModeAll    ReviewMode = "all"
)

// AIContinue, AIStopped, and AILocalOnly record whether a static decision authorizes AI.
const (
	AIContinue  = "continue"
	AIStopped   = "stopped_before_ai"
	AILocalOnly = "static_only"
)

// StaticStage binds a decision to the report and policy that produced it.
type StaticStage struct {
	Mode         ReviewMode              `json:"mode"`
	Report       staticanalysis.Result   `json:"report"`
	Decision     string                  `json:"decision"`
	StopBeforeAI staticanalysis.Severity `json:"stopBeforeAi,omitempty"`
	Digest       string                  `json:"digest"`
}

// CombinedResult keeps results of both sources independently inspectable.
type CombinedResult struct {
	SchemaVersion int                   `json:"schemaVersion"`
	Kind          string                `json:"kind"`
	Status        string                `json:"status"`
	Static        staticanalysis.Result `json:"static"`
	AI            *Result               `json:"ai,omitempty"`
	AIReason      string                `json:"aiReason"`
}

// ReviewStatus combines the completed static stage with the recorded execution outcome.
func ReviewStatus(stage *StaticStage, executionStatus, reason string) string {
	switch reason {
	case "canceled", "deadline_exceeded":
		return reason
	case "request_outcome_unknown":
		return "unknown"
	}
	if stage != nil {
		if reason == AIStopped {
			if stage.Report.Status == staticanalysis.Partial {
				return "partial"
			}
			return "stopped"
		}
		if executionStatus == "complete" && stage.Report.Status == staticanalysis.Partial {
			return "partial"
		}
	}
	if executionStatus == "" {
		return "failed"
	}
	return executionStatus
}

// AIAllowed is false for local-only reviews and reviews stopped by policy.
func (s StaticStage) AIAllowed() bool {
	return s.Mode == ModeAll && s.Decision == AIContinue
}

// AttachStaticStage sets the schema version that requires the saved static decision.
func (p *Plan) AttachStaticStage(stage *StaticStage) {
	p.Static = stage
	p.SchemaVersion = AIPlanVersion
	if stage != nil {
		p.SchemaVersion = StaticPlanVersion
	}
}

// ValidateStaticStageContext checks whether the plan carries a valid static decision for its schema version.
func (p Plan) ValidateStaticStageContext(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	switch p.SchemaVersion {
	case AIPlanVersion:
		if p.Static != nil {
			return errors.New("AI-only plan contains a static decision")
		}
		return nil
	case StaticPlanVersion:
		if p.Static == nil {
			return errors.New("review plan is missing its saved static decision")
		}
	default:
		return errors.New("unsupported review plan")
	}
	if err := p.Static.ValidateContext(ctx, p.Document.BaseSha, p.Document.StartSha, p.Document.HeadSha, p.Document.ManifestSha256); err != nil {
		return err
	}
	if !p.Static.AIAllowed() {
		return errors.New("saved static review does not allow an AI plan")
	}
	return nil
}

// ResolveStaticStage reads local settings only for a new static or combined review.
func ResolveStaticStage(ctx context.Context, snapshot review.Snapshot, cwd string, mode ReviewMode, stopBeforeAI staticanalysis.Severity, saved *StaticStage) (*StaticStage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if saved != nil {
		if mode != "" && mode != saved.Mode || stopBeforeAI != "" && stopBeforeAI != saved.StopBeforeAI {
			return nil, errors.New("requested static review settings do not match the saved decision")
		}
		if err := review.ValidateSnapshotContext(ctx, snapshot); err != nil {
			return nil, err
		}
		if err := saved.ValidateContext(ctx, snapshot.BaseSha, snapshot.StartSha, snapshot.HeadSha, snapshot.ManifestSha256); err != nil {
			return nil, err
		}
		return saved, nil
	}
	if mode == "" {
		mode = ModeAI
	}
	if err := validateStaticMode(mode, stopBeforeAI); err != nil {
		return nil, err
	}
	if mode == ModeAI {
		return nil, nil
	}
	report, err := RunStatic(ctx, snapshot, cwd)
	if err != nil {
		return nil, err
	}
	stage := &StaticStage{Mode: mode, Report: report, StopBeforeAI: stopBeforeAI}
	stage.Decision = stage.expectedDecision()
	stage.Digest, err = stage.digestContext(ctx)
	if err != nil {
		return nil, err
	}
	return stage, nil
}

// ValidateContext checks the saved decision against its pinned source before AI execution.
func (s StaticStage) ValidateContext(ctx context.Context, baseSHA, startSHA, headSHA, manifestSHA string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if (s.Mode != ModeAll && s.Mode != ModeStatic) || validateStaticMode(s.Mode, s.StopBeforeAI) != nil {
		return errors.New("saved static review mode or threshold is invalid")
	}
	report := s.Report
	if report.BaseSha != baseSHA || report.StartSha != startSHA || report.HeadSha != headSHA || report.ManifestSha256 != manifestSHA ||
		!validStaticObjectID(baseSHA) || !validStaticObjectID(startSHA) || !validStaticObjectID(headSHA) || !validStaticHash(manifestSHA) {
		return errors.New("saved static report does not match the pinned source")
	}
	digest, err := s.digestContext(ctx)
	if err != nil {
		return err
	}
	if s.Digest != digest {
		return errors.New("saved static review digest does not match its contents")
	}
	if err = validateStaticReport(ctx, report); err != nil {
		return err
	}
	if report.Context != nil {
		identity := review.Snapshot{BaseSha: baseSHA, StartSha: startSHA, HeadSha: headSHA, ManifestSha256: manifestSHA}
		if err := report.Context.Validate(ctx, identity); err != nil {
			return err
		}
	}
	if s.Decision != s.expectedDecision() {
		return errors.New("saved static review decision does not match its policy and findings")
	}
	return ctx.Err()
}

func validateStaticMode(mode ReviewMode, threshold staticanalysis.Severity) error {
	switch mode {
	case ModeAI, ModeStatic, ModeAll:
	default:
		return errors.New("unsupported review mode")
	}
	if threshold != "" && mode != ModeAll {
		return errors.New("the pre-AI stop threshold requires review mode all")
	}
	switch threshold {
	case "", staticanalysis.Warning, staticanalysis.Error, staticanalysis.Critical:
		return nil
	default:
		return errors.New("invalid pre-AI stop threshold")
	}
}

func (s StaticStage) expectedDecision() string {
	if s.Mode == ModeStatic {
		return AILocalOnly
	}
	if s.Report.MeetsSeverity(s.StopBeforeAI) {
		return AIStopped
	}
	return AIContinue
}

func (s StaticStage) digestContext(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	s.Digest = ""
	digest := sha256.New()
	if err := json.NewEncoder(digest).Encode(s); err != nil {
		return "", errors.New("static review cannot be serialized")
	}
	return hex.EncodeToString(digest.Sum(nil)), ctx.Err()
}

func validStaticObjectID(value string) bool {
	if len(value) == 40 {
		_, err := hex.DecodeString(value)
		return err == nil
	}
	return validStaticHash(value)
}

func validStaticHash(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func validateStaticReport(ctx context.Context, report staticanalysis.Result) error {
	if report.SchemaVersion != 1 || report.Kind != "StaticReviewResult" || report.CheckedFiles < 0 || report.CheckedFiles > len(report.Coverage) {
		return errors.New("saved static report metadata is invalid")
	}
	switch report.Status {
	case staticanalysis.Complete, staticanalysis.Partial:
	case staticanalysis.Skipped:
		if report.Reason == "" || report.CheckedFiles != 0 {
			return errors.New("saved static report skip metadata is invalid")
		}
	default:
		return errors.New("saved static report status is invalid")
	}
	hasPolicy := report.Policy != nil
	if hasPolicy != (report.PolicySha256 != "") || (report.CheckedFiles != 0 || report.PolicyApplied) && !hasPolicy ||
		hasPolicy && (len(report.Policy.Rules) == 0 || report.Policy.Hash() != report.PolicySha256) {
		return errors.New("saved static policy does not match its identity")
	}
	if report.CheckedFiles == 0 {
		if report.Context != nil || len(report.Analyzers) != 0 || len(report.Findings) != 0 {
			return errors.New("saved static report has analysis data without checked files")
		}
		if hasPolicy && !zeroFilesUsePolicy(report) {
			return errors.New("saved static policy does not match source coverage")
		}
		return ctx.Err()
	}
	if len(report.Analyzers) == 0 {
		return errors.New("saved static report has no analyzer identities")
	}
	analyzers := map[string]bool{}
	for _, analyzer := range report.Analyzers {
		name, version, ok := strings.Cut(analyzer, "/v")
		n, parseErr := strconv.ParseUint(version, 10, 32)
		if !ok || name == "" || parseErr != nil || n == 0 || analyzers[name] {
			return errors.New("saved static report has invalid analyzer identities")
		}
		analyzers[name] = true
	}
	if (analyzers["type-index"] || analyzers["pinned-source-context"]) != (report.Context != nil) {
		return errors.New("saved static analyzers do not match their context record")
	}
	// A saved policy can predate rules in the current registry.
	for _, finding := range report.Findings {
		if err := ctx.Err(); err != nil {
			return err
		}
		rule := report.Policy.Rule(finding.Language, finding.RuleID)
		if finding.Source != "static" || !rule.Enabled || rule.Severity != finding.Severity ||
			(finding.Threshold != nil && finding.Threshold.Value != rule.Threshold) {
			return errors.New("saved static finding does not match its policy")
		}
		switch finding.Severity {
		case staticanalysis.Info, staticanalysis.Warning, staticanalysis.Error, staticanalysis.Critical:
		default:
			return errors.New("saved static finding has an invalid severity")
		}
	}
	return ctx.Err()
}

func zeroFilesUsePolicy(report staticanalysis.Result) bool {
	for _, file := range report.Coverage {
		if file.Language == "" {
			continue
		}
		if file.Status == "limited" && report.Status == staticanalysis.Partial {
			return true
		}
		if file.Status == "skipped" && report.Status == staticanalysis.Skipped && report.Reason == "excluded_sources" {
			switch file.Reason {
			case "generated_source", "vendor_source", "configured_source_exclusion":
				return true
			}
		}
	}
	return false
}

// RunStatic validates the pinned source before reading the caller's local policy.
func RunStatic(ctx context.Context, snapshot review.Snapshot, cwd string) (staticanalysis.Result, error) {
	selection, err := staticanalysis.Select(ctx, snapshot)
	if err != nil {
		return staticanalysis.Result{}, err
	}
	var policy staticanalysis.Policy
	if selection.NeedsPolicy() {
		policy, err = staticanalysis.LoadPolicy(cwd)
		if err != nil {
			return staticanalysis.Result{}, fmt.Errorf("%w: %w", ErrStaticConfiguration, err)
		}
	}
	return selection.Analyze(ctx, policy)
}
