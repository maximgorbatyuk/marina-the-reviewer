package staticanalysis

import (
	"context"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type sourceMetrics struct {
	packageName            string
	codeLines              int
	functions              []functionMetrics
	branchRegions          []functionMetrics
	complete               bool
	reason                 string
	types                  []typePart
	typeAliases            map[string]string
	webModule              bool
	semanticIssues         []semanticIssue
	semanticReasons        map[RuleID]string
	goNames                map[string]bool
	goErrorResults         map[string]goErrorSignature
	goConstrained          bool
	duplicateTokens        []metricToken
	duplicateTokenLimited  bool
	duplicateContent       string
	duplicateBoundaries    map[int]bool
	duplicateBlockExcluded []branchSpan
	javaInitializers       []branchSpan
	duplicateLiterals      []duplicateLiteral
	duplicateLiteralReason string
	javaLiteralCatalog     javaLiteralCatalog
	javaScenarios          map[int][]javaScenarioProof
	style                  styleEvidence
}

type goFunctionEvidence struct {
	goAssignment      string
	goBooleanParams   []goBooleanParameter
	goBooleanExternal int
}

type functionMetrics struct {
	goFunctionEvidence
	owner, name, signature, fingerprint, parent string
	callbackSite                                string
	closure                                     bool
	position                                    Range
	values                                      map[RuleID]int
	bodyReason                                  string
	ruleReasons                                 map[RuleID]string
	branchIssues                                []branchIssue
	limitedSwitches                             map[string]bool
	booleanUnknown, booleanDynamic              int
	booleanReferences                           []booleanParameterReference
	semanticIssues                              []semanticIssue
	duplicateBody                               branchSpan
	duplicateShape                              string
	duplicateSynthetic                          bool
	duplicateProxy                              *webProxyMock
	callChainRange                              Range
	javaMvcChains                               []javaMvcEvidence
	javaSharedCalls                             javaSharedCalls
	javaLambdaTarget                            string
	javaCallbackSite                            string
	javaForwardArity                            int
}

type booleanParameterReference struct {
	name  string
	count int
}

func (f functionMetrics) limitation(id RuleID) string {
	if reason := f.ruleReasons[id]; reason != "" {
		return reason
	}
	return f.bodyReason
}

type structuralFileResult struct {
	findings        []Finding
	fileReason      string
	symbolReason    string
	ruleReasons     map[RuleID]string
	ruleLimitations map[RuleID][]RuleLimitation
	textMoves       []textMove
}

const maxRuleLimitations = 32

func (result *structuralFileResult) limitRuleAt(id RuleID, detail RuleLimitation) {
	result.limitRule(id, detail.Reason)
	if result.ruleLimitations == nil {
		result.ruleLimitations = map[RuleID][]RuleLimitation{}
	}
	details := result.ruleLimitations[id]
	if len(details) < maxRuleLimitations && !slices.Contains(details, detail) {
		result.ruleLimitations[id] = append(details, detail)
	}
}

func (result *structuralFileResult) limitRule(id RuleID, reason string) {
	if reason == "" {
		return
	}
	if result.ruleReasons == nil {
		result.ruleReasons = map[RuleID]string{}
	}
	result.ruleReasons[id] = preferredLimitation(result.ruleReasons[id], reason)
}

type languageAnalysis struct {
	language      Language
	policy        Policy
	parse         sourceMetricsParser
	before, after []analyzedSource
	base          map[string]sourceMetrics
	headPaths     map[string]bool
	results       map[string]structuralFileResult
}

func (s Selection) analyzeLanguage(ctx context.Context, policy Policy, language Language,
	parse sourceMetricsParser) (map[string]structuralFileResult, error) {
	checks := s.languageChecks(ctx, policy, language)
	if !checks.required {
		return map[string]structuralFileResult{}, nil
	}
	results := s.checkedLanguageFiles(language)
	if len(results) == 0 {
		return results, nil
	}
	if language == Go {
		s = withGoContext(ctx, s)
		s.goModules[review.Base] = s.pinnedGoModules(review.Base)
		s.goModules[review.Head] = s.pinnedGoModules(review.Head)
		parse = goPinnedParser(s, policy, parse)
	}
	before, base, err := s.parseBaseSources(ctx, policy, language, parse)
	if err != nil {
		return nil, err
	}
	analysis := languageAnalysis{
		language: language, policy: policy, parse: parse, results: results,
		before: before, base: base,
	}
	if err := s.parseHeadSources(ctx, &analysis); err != nil {
		return nil, err
	}
	if language == Go {
		s.resolveGoEvidence(ctx, policy, analysis.before, analysis.after, analysis.base)
	}
	analysis.compareSourceEvidence(ctx)
	if checks.typeIndex {
		if err := s.analyzeTypes(ctx, analysis); err != nil {
			return nil, err
		}
	}
	return s.compareLanguageSymbols(ctx, analysis, checks)
}

type languageChecks struct {
	required, symbols, typeIndex, style, textMoves bool
}

func (s Selection) languageChecks(ctx context.Context, policy Policy, language Language) languageChecks {
	metrics := slices.ContainsFunc(structuralRuleIDs(), func(id RuleID) bool {
		return id != MaxFileLines && policy.Rule(language, id).Enabled
	})
	symbols := metrics || branchesEnabled(policy, language) || semanticEnabled(policy, language, false)
	style := styleEnabled(policy, language)
	textMoves := s.hasCrossFileFormattingCandidates(ctx, policy, language)
	typeIndex := typesEnabled(policy, language) || duplicatesEnabled(policy, language) ||
		policy.Rule(language, MaxBooleanParameters).Enabled
	required := symbols || typeIndex || style || textMoves ||
		policy.Rule(language, MaxFileLines).Enabled || semanticEnabled(policy, language, true)
	return languageChecks{required, symbols, typeIndex, style, textMoves}
}

func (s Selection) compareLanguageSymbols(ctx context.Context, a languageAnalysis,
	checks languageChecks) (map[string]structuralFileResult, error) {
	policy, language, results := a.policy, a.language, a.results
	before, after := a.before, a.after
	if !checks.symbols && !checks.style && !checks.textMoves {
		return results, nil
	}
	if language == Go && policy.Rule(Go, MaxBooleanParameters).Enabled {
		resolveGoBooleanParameters(ctx, before, s.goModules[review.Base].externalEvidence())
		resolveGoBooleanParameters(ctx, after, s.goModules[review.Head].externalEvidence())
	}
	after = s.includeCopyOrigins(language, after, a.base, a.headPaths)
	matches, err := matchFunctions(ctx, before, after)
	if err != nil {
		return nil, err
	}
	if checks.textMoves {
		collectFormattingMoves(ctx, before, after, matches, results)
	}
	if checks.style {
		// Synthetic fragments have no pinned digest and must bypass the snapshot cache.
		if err := compareStyle(
			ctx, policy, language, before, after, matches, structuralAdapters[language].parse, results,
		); err != nil {
			return nil, err
		}
	}
	if !checks.symbols {
		return results, ctx.Err()
	}
	a.compareFunctionEvidence(ctx, structuralRuleIDs(), matches)
	return results, ctx.Err()
}

func (s Selection) checkedLanguageFiles(language Language) map[string]structuralFileResult {
	results := map[string]structuralFileResult{}
	for _, selected := range s.files {
		if selected.coverage.Language == language && selected.coverage.Status == coverageChecked {
			results[selected.coverage.Path] = structuralFileResult{}
		}
	}
	return results
}

type sourceMetricsParser func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error)

func (s Selection) parseBaseSources(
	ctx context.Context, policy Policy, language Language, parse sourceMetricsParser,
) ([]analyzedSource, map[string]sourceMetrics, error) {
	var before []analyzedSource
	base := map[string]sourceMetrics{}
	for i := range s.snapshot.Files {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		file := &s.snapshot.Files[i]
		// A binary or unavailable Head does not make the regular Base unmeasurable.
		if source := file.Base; source != nil && !file.BaseIsSymlink && DetectLanguage(source.Path) == language &&
			policy.sourceExclusion(source.Path, source) == "" &&
			(!file.IsLFS || !strings.HasPrefix(source.Content, "version https://git-lfs.github.com/spec/v1\n")) {
			if _, exists := base[source.Path]; !exists {
				_, suffix := matchLanguage(source.Path)
				parsed, err := parse(ctx, source, suffix)
				if err != nil {
					return nil, nil, err
				}
				base[source.Path] = parsed
				before = append(before, analyzedSource{path: source.Path, language: language, metrics: parsed})
			}
		}
	}
	return before, base, nil
}

func (s Selection) parseHeadSources(ctx context.Context, analysis *languageAnalysis) error {
	analysis.headPaths = map[string]bool{}
	for i := range s.snapshot.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		file := &s.snapshot.Files[i]
		language, suffix := matchLanguage(file.NewPath)
		if file.Operation == "D" || language != analysis.language ||
			analysis.policy.sourceExclusion(file.NewPath, file.Head) != "" {
			continue
		}
		entry, err := analysis.parseHeadSource(ctx, file, suffix)
		if err != nil {
			return err
		}
		analysis.headPaths[file.NewPath] = true
		analysis.after = append(analysis.after, entry)
	}
	return nil
}

func (a languageAnalysis) parseHeadSource(ctx context.Context, file *review.FileSnapshot,
	suffix string) (analyzedSource, error) {
	entry := analyzedSource{path: file.NewPath, language: a.language, hunks: file.Hunks}
	if file.Operation != "A" && file.Operation != "C" && a.policy.sourceExclusion(file.OldPath, file.Base) == "" {
		entry.predecessor = file.OldPath
		entry.baseUnavailable = !a.base[file.OldPath].complete
	}
	if !structuralHeadAvailable(file) {
		// A surviving path with opaque content cannot prove an old declaration disappeared.
		return entry, nil
	}
	parsed, exists := a.base[file.NewPath]
	if !exists || !a.sameSourceEvidence(file) {
		var err error
		parsed, err = a.parse(ctx, file.Head, suffix)
		if err != nil {
			return analyzedSource{}, err
		}
	}
	entry.metrics = parsed
	measureSelectedSource(&entry, a.policy, a.base[entry.predecessor], a.results)
	return entry, nil
}

func (a languageAnalysis) sameSourceEvidence(file *review.FileSnapshot) bool {
	// Go bindings can change with other files in the package.
	if a.language == Go || file.Base == nil ||
		(a.language == JavaScript || a.language == TypeScript) && a.policy.Rule(a.language, UnusedImport).Enabled {
		return false
	}
	return file.Base.Path == file.Head.Path && file.Base.Content == file.Head.Content
}

func structuralHeadAvailable(file *review.FileSnapshot) bool {
	return file.Head != nil && !file.HeadIsSymlink && !file.IsBinary && !file.IsLFS && !file.IsSubmodule
}

func measureSelectedSource(
	entry *analyzedSource, policy Policy, base sourceMetrics, results map[string]structuralFileResult,
) {
	result, selected := results[entry.path]
	if !selected {
		return
	}

	var reason string
	switch {
	case !entry.metrics.complete:
		reason = entry.metrics.reason
		if reason == "" {
			reason = string(entry.language) + "_syntax_incomplete"
		}
	case entry.baseUnavailable:
		reason = string(entry.language) + "_base_unavailable"
	default:
		entry.report = true
		var previous *int
		if entry.predecessor != "" {
			value := base.codeLines
			previous = &value
		}
		if finding, ok := structuralMetricFinding(
			MaxFileLines, policy.Rule(entry.language, MaxFileLines), textLineRange(1, 1, 1),
			previous, entry.metrics.codeLines,
		); ok {
			result.findings = append(result.findings, finding)
		}
	}
	result.fileReason, result.symbolReason = reason, reason
	results[entry.path] = result
}

func (s Selection) resolveGoEvidence(ctx context.Context, policy Policy, before, after []analyzedSource,
	base map[string]sourceMetrics) {
	if !semanticEnabled(policy, Go, false) && !semanticEnabled(policy, Go, true) {
		return
	}
	if policy.Rule(Go, IgnoredError).Enabled {
		resolveGoPackageDiscards(ctx, before, s.goModules[review.Base].externalEvidence())
		resolveGoPackageDiscards(ctx, after, s.goModules[review.Head].externalEvidence())
	}
	limitShadowedGoNames(ctx, before)
	limitShadowedGoNames(ctx, after)
	for _, prior := range before {
		base[prior.path] = prior.metrics
	}
}

func (a languageAnalysis) compareSourceEvidence(ctx context.Context) {
	policy, language := a.policy, a.language
	semantic := semanticEnabled(policy, language, true)
	for _, entry := range a.after {
		if !entry.report {
			continue
		}
		prior := a.base[entry.predecessor]
		result := a.results[entry.path]
		result.compareBranchRegions(ctx, prior.branchRegions, entry, policy)
		if semantic {
			base := semanticRevision{
				issues:     prior.semanticIssues,
				limitation: func(id RuleID) string { return prior.semanticReasons[id] },
			}
			head := semanticRevision{
				issues:     entry.metrics.semanticIssues,
				limitation: func(id RuleID) string { return entry.metrics.semanticReasons[id] },
			}
			a.compareSemantic(ctx, &result, base, head, nil)
		}
		a.results[entry.path] = result
	}
}

func (s Selection) includeCopyOrigins(
	language Language, after []analyzedSource, base map[string]sourceMetrics, headPaths map[string]bool,
) []analyzedSource {
	for _, file := range s.snapshot.Files {
		if file.Operation == "C" && !headPaths[file.OldPath] && base[file.OldPath].complete {
			// A copy leaves its source behind, even if that source was omitted from the context.
			after = append(after, analyzedSource{path: file.OldPath, predecessor: file.OldPath, language: language, metrics: base[file.OldPath]})
			headPaths[file.OldPath] = true
		}
	}
	return after
}

func (a languageAnalysis) compareFunctionEvidence(ctx context.Context, ids []RuleID, matches []functionMatch) {
	policy, language, results := a.policy, a.language, a.results
	for _, match := range matches {
		if err := ctx.Err(); err != nil {
			return
		}
		result := results[match.file]
		if match.ambiguous {
			result.limitAmbiguousFunction(policy, language, ids, match)
			results[match.file] = result
			continue
		}
		result.compareFunctionMetrics(policy, language, ids, match)
		result.compareBranches(ctx, match, language, policy)
		var old functionMetrics
		if match.before != nil {
			old = *match.before
		}
		base := semanticRevision{old.semanticIssues, old.limitation}
		head := semanticRevision{match.function.semanticIssues, match.function.limitation}
		a.compareSemantic(ctx, &result, base, head, &match.function)
		results[match.file] = result
	}
}

func (result *structuralFileResult) limitAmbiguousFunction(policy Policy, language Language, ids []RuleID, match functionMatch) {
	function := match.function
	detail := RuleLimitation{
		Reason:   string(language) + "_symbol_comparison_limited",
		Revision: "head", Path: match.file, Symbol: function.name, Line: function.position.StartLine,
	}
	for _, id := range ids {
		setting := policy.Rule(language, id)
		if id == MaxFileLines || !setting.Enabled {
			continue
		}
		value, available := function.values[id]
		if id == MaxBooleanParameters {
			value += function.booleanUnknown
		}
		if !available || value > setting.Threshold {
			result.limitRuleAt(id, detail)
		}
	}
	for _, id := range branchRuleIDs() {
		if policy.Rule(language, id).Enabled && applicableBranchRule(language, id) &&
			(function.limitation(id) != "" || id == DuplicateSwitchCases && len(function.limitedSwitches) != 0 ||
				slices.ContainsFunc(function.branchIssues, func(issue branchIssue) bool { return issue.rule == id })) {
			result.limitRuleAt(id, detail)
		}
	}
	for _, id := range semanticRuleIDs() {
		if semanticScope(id, false) && semanticApplicable(language, id) && policy.Rule(language, id).Enabled &&
			(function.limitation(id) != "" || slices.ContainsFunc(function.semanticIssues, func(issue semanticIssue) bool { return issue.rule == id })) {
			result.limitRuleAt(id, detail)
		}
	}
}

func (result *structuralFileResult) compareFunctionMetrics(
	policy Policy, language Language, ids []RuleID, match functionMatch,
) {
	for _, id := range ids {
		rule := policy.Rule(language, id)
		if id == MaxFileLines || !rule.Enabled {
			continue
		}
		value, measured := result.measureHeadFunction(id, rule, &match.function, language, match.file)
		if !measured {
			continue
		}
		previous, comparableBase := result.measureBaseFunction(id, rule, match.before, language, value, match.beforePath)
		if !comparableBase {
			continue
		}
		finding, ok := structuralMetricFinding(id, rule, match.function.position, previous, value)
		if !ok {
			continue
		}
		if len(result.findings) == maxAnalyzerFindingsPerFile {
			result.symbolReason = string(language) + "_finding_limit"
			break
		}
		finding.DeclaringType, finding.Symbol = match.function.owner, match.function.name
		if id == MaxCallChainLength {
			refineCallChainFinding(&finding, match)
		}
		result.findings = append(result.findings, finding)
	}
}

func (result *structuralFileResult) measureHeadFunction(
	id RuleID, rule RuleSettings, function *functionMetrics, language Language, path string,
) (int, bool) {
	value, measured := function.values[id]
	if id == MaxBooleanParameters && measured && function.booleanUnknown > 0 {
		if value+function.booleanUnknown > rule.Threshold {
			result.limitRuleAt(id, RuleLimitation{
				Reason: booleanParameterLimitation(function, false), Revision: "head", Path: path,
				Symbol: function.name, Line: function.position.StartLine, Dependency: coverageDependencyName(function.javaLambdaTarget),
			})
		}
		if value <= rule.Threshold {
			return 0, false
		}
	}
	if !measured {
		reason := function.limitation(id)
		if reason == "" {
			reason = string(language) + "_metric_unavailable"
		}
		result.limitRule(id, reason)
		return 0, false
	}
	return value, true
}

func (result *structuralFileResult) measureBaseFunction(
	id RuleID, rule RuleSettings, before *functionMetrics, language Language, value int, path string,
) (*int, bool) {
	var previous *int
	if before != nil {
		old, measured := before.values[id]
		if id == MaxBooleanParameters && before.booleanUnknown > 0 {
			if value > rule.Threshold && value > old {
				result.limitRuleAt(id, RuleLimitation{
					Reason: booleanParameterLimitation(before, true), Revision: "base", Path: path,
					Symbol: before.name, Line: before.position.StartLine, Dependency: coverageDependencyName(before.javaLambdaTarget),
				})
			}
			if value <= old+before.booleanUnknown {
				return nil, false
			}
		}
		if !measured {
			reason := before.limitation(id)
			if reason == "" {
				reason = string(language) + "_symbol_comparison_limited"
			}
			result.limitRule(id, reason)
			return nil, false
		}
		previous = &old
	}
	return previous, true
}

func booleanParameterLimitation(function *functionMetrics, base bool) string {
	if function.booleanUnknown == function.booleanDynamic {
		return dynamicBooleanParameter
	}
	if function.booleanUnknown == function.goBooleanExternal {
		return externalGoBooleanType
	}
	if base {
		return "boolean_parameter_base_type_unproven"
	}
	return "boolean_parameter_type_unproven"
}

var structuralMetricLabels = map[RuleID]string{
	MaxFileLines: "Code lines in the file", MaxFunctionLines: "Code lines in the function", MaxCyclomaticComplexity: "Cyclomatic complexity",
	MaxNestingDepth: "Control-flow nesting depth", MaxParameters: "Input parameters", MaxBooleanOperators: "Boolean operators in an expression",
	MaxCognitiveComplexity: "Cognitive complexity", MaxNestedLoops: "Nested loop depth", MaxLocalVariables: "Local variables",
	MaxSwitchCases: "Branches in a selection", MaxCallChainLength: "Calls in a chain",
	MaxBooleanParameters: "Parameters with a boolean type", MaxMethodsPerType: "Methods declared by the type",
	MaxFieldsPerType: "Fields declared by the type", MaxDependenciesPerType: "Direct dependencies of the type",
	MaxReferencedTypes: "Distinct types referenced by the declaration",
}

func structuralMetricFinding(id RuleID, rule RuleSettings, position Range, base *int, head int) (Finding, bool) {
	if !rule.Enabled || head <= rule.Threshold || base != nil && head <= *base {
		return Finding{}, false
	}
	return measuredFinding(id, rule, position, structuralMetricLabels[id]+" exceeds the configured maximum", head, base), true
}
