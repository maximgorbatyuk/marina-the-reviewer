// Package staticanalysis checks source changes from pinned Git snapshots.
package staticanalysis

import (
	"cmp"
	"context"
	"maps"
	"slices"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const (
	maxAnalyzerFindingsPerFile = 4096
	coverageChecked            = "checked"
	coverageLimited            = "limited"
	unsupportedLanguage        = "unsupported_language"
)

// Status distinguishes completed analysis from gaps in coverage.
type Status string

// A readable diff may contain no source that this analyzer supports.
const (
	Complete Status = "complete"
	Partial  Status = "partial"
	Skipped  Status = "skipped"
)

// Range uses one-based physical lines and character columns with an exclusive end.
type Range struct {
	StartLine   int `json:"startLine"`
	StartColumn int `json:"startColumn"`
	EndLine     int `json:"endLine"`
	EndColumn   int `json:"endColumn"`
}

// Threshold keeps minimum and maximum comparisons distinct in reports.
type Threshold struct {
	Kind  Bound `json:"kind"`
	Value int   `json:"value"`
}

// RelatedLocation locates evidence associated with a finding.
type RelatedLocation struct {
	Path  string `json:"path"`
	Range Range  `json:"range"`
}

// Finding records a change in Head and the available measurements behind it.
type Finding struct {
	Source                string            `json:"source"`
	RuleID                RuleID            `json:"ruleId"`
	Language              Language          `json:"language"`
	Severity              Severity          `json:"severity"`
	Path                  string            `json:"path"`
	DeclaringType         string            `json:"declaringType,omitempty"`
	Symbol                string            `json:"symbol,omitempty"`
	Range                 Range             `json:"range"`
	SymbolRange           *Range            `json:"symbolRange,omitempty"`
	Related               []RelatedLocation `json:"related,omitempty"`
	Message               string            `json:"message"`
	Base                  *int              `json:"base,omitempty"`
	Head                  *int              `json:"head,omitempty"`
	Delta                 *int              `json:"delta,omitempty"`
	Threshold             *Threshold        `json:"threshold,omitempty"`
	Publication           *Publication      `json:"publication,omitempty"`
	StringDuplicateAnchor *RelatedLocation  `json:"stringDuplicateAnchor,omitempty"`

	publicationCause      string
	publicationExtraction []RelatedLocation
}

// RuleCoverage distinguishes a clear check from a rule that was disabled or limited.
type RuleCoverage struct {
	RuleID          RuleID           `json:"ruleId"`
	Status          string           `json:"status"`
	Reason          string           `json:"reason,omitempty"`
	EvidenceLimited bool             `json:"evidenceLimited,omitempty"`
	Limitations     []RuleLimitation `json:"limitations,omitempty"`
}

// RuleLimitation locates a missing fact for an individual check.
type RuleLimitation struct {
	Reason     string `json:"reason"`
	Revision   string `json:"revision,omitempty"`
	Path       string `json:"path,omitempty"`
	Symbol     string `json:"symbol,omitempty"`
	Line       int    `json:"line,omitempty"`
	Dependency string `json:"dependency,omitempty"`
}

// FileCoverage records why a changed file could not be fully checked.
type FileCoverage struct {
	Path     string         `json:"path"`
	Language Language       `json:"language,omitempty"`
	Status   string         `json:"status"`
	Reason   string         `json:"reason,omitempty"`
	Rules    []RuleCoverage `json:"rules,omitempty"`
}

// Result retains the source and policy identity needed to reproduce a static report.
type Result struct {
	SchemaVersion  int                         `json:"schemaVersion"`
	Kind           string                      `json:"kind"`
	BaseSha        string                      `json:"baseSha"`
	StartSha       string                      `json:"startSha"`
	HeadSha        string                      `json:"headSha"`
	ManifestSha256 string                      `json:"manifestSha256"`
	PolicyApplied  bool                        `json:"policyApplied,omitempty"`
	Policy         *Policy                     `json:"policy,omitempty"`
	PolicySha256   string                      `json:"policySha256,omitempty"`
	Context        *review.StaticContextRecord `json:"context,omitempty"`
	Analyzers      []string                    `json:"analyzers"`
	Status         Status                      `json:"status"`
	Reason         string                      `json:"reason,omitempty"`
	CheckedFiles   int                         `json:"checkedFiles"`
	Coverage       []FileCoverage              `json:"coverage"`
	Findings       []Finding                   `json:"findings"`
}

// MeetsSeverity treats an unspecified minimum as an inactive threshold.
func (r Result) MeetsSeverity(minimum Severity) bool {
	rank := func(s Severity) int {
		switch s {
		case Info:
			return 1
		case Warning:
			return 2
		case Error:
			return 3
		case Critical:
			return 4
		}
		return 0
	}
	threshold := rank(minimum)
	return threshold != 0 && slices.ContainsFunc(r.Findings, func(f Finding) bool { return rank(f.Severity) >= threshold })
}

// Selection keeps snapshots validated before the caller reads local settings.
type Selection struct {
	goModules   [2]goModuleIndex
	snapshot    review.Snapshot
	files       []selectedFile
	checked     int
	context     *review.StaticContext
	webCache    map[webSourceKey]sourceMetrics
	webProjects [2]webProject
	typeContext bool
}

type selectedFile struct {
	file     *review.FileSnapshot
	coverage FileCoverage
}

// RulesForLanguage lists checks that an invocation can currently perform for a language.
func RulesForLanguage(language Language) []RuleID {
	if !IsSupportedLanguage(language) {
		return nil
	}
	ids := formattingRuleIDs()
	if _, exists := structuralAdapters[language]; exists {
		ids = append(ids, structuralRuleIDs()...)
		for _, id := range branchRuleIDs() {
			if applicableBranchRule(language, id) {
				ids = append(ids, id)
			}
		}
		ids = append(ids, typeRuleIDs()...)
		for _, id := range semanticRuleIDs() {
			if semanticApplicable(language, id) {
				ids = append(ids, id)
			}
		}
		ids = append(ids, duplicateRuleIDs()...)
		ids = append(ids, styleRuleIDs()...)
	}
	return ids
}

// Select validates the snapshot before it can influence configuration or rule selection.
func Select(ctx context.Context, snapshot review.Snapshot) (Selection, error) {
	if err := review.ValidateSnapshotContext(ctx, snapshot); err != nil {
		return Selection{}, err
	}
	selection := Selection{snapshot: snapshot}
	for i := range snapshot.Files {
		if err := ctx.Err(); err != nil {
			return Selection{}, err
		}
		file := &snapshot.Files[i]
		if file.Operation == "context" {
			continue
		}
		coverage := initialCoverage(file)
		if coverage.Status == coverageChecked {
			selection.checked++
		}
		selection.files = append(selection.files, selectedFile{file, coverage})
	}
	return selection, nil
}

func initialCoverage(file *review.FileSnapshot) FileCoverage {
	coverage := FileCoverage{Path: file.NewPath, Language: DetectLanguage(file.NewPath), Status: coverageChecked}
	switch {
	case file.Operation == "D":
		coverage.Status, coverage.Reason = string(Skipped), "deleted_source"
	case coverage.Language == "":
		coverage.Status, coverage.Reason = string(Skipped), unsupportedLanguage
	case file.HeadIsSymlink || file.BaseIsSymlink:
		coverage.Status, coverage.Reason = coverageLimited, "symbolic_link"
	case file.IsSubmodule:
		coverage.Status, coverage.Reason = coverageLimited, "submodule"
	case file.IsLFS:
		coverage.Status, coverage.Reason = coverageLimited, "external_lfs_source"
	case file.IsBinary:
		coverage.Status, coverage.Reason = coverageLimited, "binary_source"
	case file.SkipReason != "" || file.Head == nil || file.Base == nil && file.Operation != "A":
		coverage.Status, coverage.Reason = coverageLimited, "source_unavailable"

	}
	return coverage
}

// NeedsPolicy allows path exclusions even when supported files cannot be read.
func (s Selection) NeedsPolicy() bool {
	return slices.ContainsFunc(s.files, func(file selectedFile) bool {
		return file.coverage.Status == coverageChecked || file.coverage.Status == coverageLimited
	})
}

// Analyze applies the same resolved policy to both sides of each change.
func (s Selection) Analyze(ctx context.Context, policy Policy) (Result, error) {
	needsPolicy := s.NeedsPolicy()
	if needsPolicy {
		if err := policy.Validate(); err != nil {
			return Result{}, err
		}
		if err := s.applyExclusions(ctx, policy); err != nil {
			return Result{}, err
		}
	}
	result := Result{
		SchemaVersion: 1, Kind: "StaticReviewResult", Status: Complete,
		BaseSha: s.snapshot.BaseSha, StartSha: s.snapshot.StartSha, HeadSha: s.snapshot.HeadSha,
		ManifestSha256: s.snapshot.ManifestSha256,
		Analyzers:      []string{}, Coverage: []FileCoverage{}, Findings: []Finding{}, CheckedFiles: s.checked,
	}
	if needsPolicy {
		result.PolicyApplied, result.Policy, result.PolicySha256 = true, &policy, policy.Hash()
	}
	if err := s.prepareSources(ctx, policy, &result); err != nil {
		return Result{}, err
	}
	structures, err := s.analyzeSources(ctx, policy, &result)
	if err != nil {
		return Result{}, err
	}
	if err := s.collectCoverage(ctx, policy, structures, &result); err != nil {
		return Result{}, err
	}
	if err := s.finalizePublication(ctx, result.Findings); err != nil {
		return Result{}, err
	}
	slices.SortFunc(result.Coverage, func(a, b FileCoverage) int { return cmp.Compare(a.Path, b.Path) })
	slices.SortStableFunc(result.Findings, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Range.StartLine, b.Range.StartLine),
			cmp.Compare(a.Range.StartColumn, b.Range.StartColumn), cmp.Compare(a.RuleID, b.RuleID),
			slices.CompareFunc(a.Related, b.Related, compareRelatedLocations),
			cmp.Compare(a.Range.EndLine, b.Range.EndLine), cmp.Compare(a.Range.EndColumn, b.Range.EndColumn))
	})
	return result, ctx.Err()
}

func (s *Selection) prepareSources(ctx context.Context, policy Policy, result *Result) error {
	if s.checked == 0 {
		return nil
	}
	s.webCache = map[webSourceKey]sourceMetrics{}
	result.Analyzers = append(result.Analyzers, "text-formatting/v1")
	if err := s.prepareTypeContext(ctx, policy); err != nil {
		return err
	}
	s.webProjects = pinnedWebProjects(ctx, s.snapshot, s.context, policy)
	if s.context == nil {
		return nil
	}
	metadata := s.context.Record()
	result.Context = &metadata
	if s.typeContext {
		result.Analyzers = append(result.Analyzers, "type-index/v1")
	} else {
		result.Analyzers = append(result.Analyzers, "pinned-source-context/v1")
	}
	return nil
}

func (s Selection) analyzeSources(ctx context.Context, policy Policy,
	result *Result) (map[string]structuralFileResult, error) {
	structuralFiles := map[string]structuralFileResult{}
	checkedBranches := false
	checkedSemantics := false
	checkedDuplicates := false
	checkedStyle := false
	for _, language := range SupportedLanguages() {
		adapter, exists := structuralAdapters[language]
		if !exists {
			continue
		}
		files, err := s.analyzeLanguage(ctx, policy, language, s.parseMetrics)
		if err != nil {
			return nil, err
		}
		if len(files) == 0 {
			continue
		}
		maps.Copy(structuralFiles, files)
		result.Analyzers = append(result.Analyzers, adapter.identity)
		checkedBranches = checkedBranches || branchesEnabled(policy, language)
		checkedSemantics = checkedSemantics || semanticEnabled(policy, language, false) ||
			semanticEnabled(policy, language, true)
		checkedDuplicates = checkedDuplicates || duplicatesEnabled(policy, language)
		checkedStyle = checkedStyle || styleEnabled(policy, language)
	}
	if checkedBranches {
		result.Analyzers = append(result.Analyzers, "syntax-branches/v1")
	}
	if checkedSemantics {
		result.Analyzers = append(result.Analyzers, "syntax-semantics/v1")
	}
	if checkedDuplicates {
		result.Analyzers = append(result.Analyzers, "normalized-duplicates/v1")
	}
	if checkedStyle {
		result.Analyzers = append(result.Analyzers, "source-conventions/v1")
	}
	return structuralFiles, nil
}

func (s Selection) collectCoverage(ctx context.Context, policy Policy, structures map[string]structuralFileResult,
	result *Result) error {
	unsupported := 0
	excluded := 0
	for _, selection := range s.files {
		if err := ctx.Err(); err != nil {
			return err
		}
		coverage := selection.coverage
		if coverage.Status == coverageChecked {
			if err := result.addFile(ctx, policy, selection.file, &coverage, structures[coverage.Path]); err != nil {
				return err
			}
		}
		if coverage.Status == coverageLimited {
			result.Status = Partial
		}
		switch coverage.Reason {
		case unsupportedLanguage:
			unsupported++
		case "generated_source", "vendor_source", "configured_source_exclusion":
			excluded++
		}
		result.Coverage = append(result.Coverage, coverage)
	}
	if result.Status == Complete && s.checked == 0 {
		result.Status = Skipped
		result.Reason = skippedReason(len(s.files), unsupported, excluded)
	}
	return nil
}

func skippedReason(total, unsupported, excluded int) string {
	switch {
	case total == 0:
		return "empty_diff"
	case unsupported == total:
		return unsupportedLanguage
	case excluded != 0:
		return "excluded_sources"
	default:
		return "no_changed_sources"
	}
}

func (r *Result) addFile(ctx context.Context, policy Policy, file *review.FileSnapshot,
	coverage *FileCoverage, structure structuralFileResult) error {
	var base *string
	if file.Base != nil {
		base = &file.Base.Content
	}
	findings, reasons, err := compareText(ctx, policy, coverage.Language, textComparison{
		base: base, head: file.Head.Content, hunks: file.Hunks, moves: structure.textMoves,
	})
	if err != nil {
		return err
	}
	violations := map[RuleID]bool{}
	for _, finding := range append(findings, structure.findings...) {
		finding.Path, finding.Source, finding.Language = coverage.Path, "static", coverage.Language
		r.Findings = append(r.Findings, finding)
		violations[finding.RuleID] = true
	}
	for _, id := range formattingRuleIDs() {
		coverage.addRule(id, policy, violations[id], reasons[id])
	}
	if _, exists := structuralAdapters[coverage.Language]; exists {
		coverage.addStructuralRules(policy, structure, violations)
	}
	return nil
}

func (file *FileCoverage) addStructuralRules(policy Policy, structure structuralFileResult,
	violations map[RuleID]bool) {
	for _, id := range append(structuralRuleIDs(), branchRuleIDs()...) {
		if !applicableBranchRule(file.Language, id) {
			file.notApplicable(id)
			continue
		}
		reason := cmp.Or(structure.symbolReason, structure.ruleReasons[id])
		if id == MaxFileLines {
			reason = structure.fileReason
		}
		file.addRule(id, policy, violations[id], reason)
		file.addRuleLimitations(structure.ruleLimitations[id])
	}
	addFileRules := func(ids []RuleID) {
		for _, id := range ids {
			file.addRule(id, policy, violations[id], cmp.Or(structure.fileReason, structure.ruleReasons[id]))
			file.addRuleLimitations(structure.ruleLimitations[id])
		}
	}
	addFileRules(typeRuleIDs())
	for _, id := range semanticRuleIDs() {
		if !semanticApplicable(file.Language, id) {
			file.notApplicable(id)
			continue
		}
		reason := structure.symbolReason
		if id == UnusedImport {
			reason = structure.fileReason
		}
		file.addRule(id, policy, violations[id], cmp.Or(reason, structure.ruleReasons[id]))
		file.addRuleLimitations(structure.ruleLimitations[id])
	}
	addFileRules(duplicateRuleIDs())
	addFileRules(styleRuleIDs())
}

func (file *FileCoverage) addRuleLimitations(details []RuleLimitation) {
	rule := &file.Rules[len(file.Rules)-1]
	if rule.Reason != "" {
		rule.Limitations = details
	}
}

func (file *FileCoverage) notApplicable(id RuleID) {
	file.Rules = append(file.Rules, RuleCoverage{
		RuleID: id, Status: "not_applicable", Reason: "syntax_not_applicable",
	})
}

func compareRelatedLocations(a, b RelatedLocation) int {
	return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Range.StartLine, b.Range.StartLine),
		cmp.Compare(a.Range.StartColumn, b.Range.StartColumn), cmp.Compare(a.Range.EndLine, b.Range.EndLine),
		cmp.Compare(a.Range.EndColumn, b.Range.EndColumn))
}

const (
	dynamicBooleanParameter = "dynamic_boolean_parameter_type_unproven"
	externalGoErrorType     = "external_go_error_result_unverified"
	externalGoBooleanType   = "external_go_boolean_parameter_type_unverified"
	externalGoReference     = "external_go_referenced_type_unverified"
)

func evidenceLimited(reason string) bool {
	switch reason {
	case dynamicBooleanParameter, externalGoErrorType, externalGoBooleanType, externalGoReference:
		return true
	default:
		return false
	}
}

func preferredLimitation(current, next string) string {
	if current == "" || evidenceLimited(current) && next != "" && !evidenceLimited(next) {
		return next
	}
	return current
}

func (file *FileCoverage) addRule(id RuleID, policy Policy, violation bool, reason string) {
	rule := RuleCoverage{RuleID: id, Status: "passed", Reason: reason}
	switch {
	case !policy.Rule(file.Language, id).Enabled:
		rule.Status, rule.Reason = "disabled", ""
	case violation:
		rule.Status = "violation"
	case reason != "":
		rule.Status = coverageLimited
	}
	rule.EvidenceLimited = evidenceLimited(rule.Reason)
	if rule.Reason != "" && !rule.EvidenceLimited {
		file.Status = coverageLimited
		if file.Reason == "" {
			file.Reason = rule.Reason
		}
	}
	file.Rules = append(file.Rules, rule)
}
