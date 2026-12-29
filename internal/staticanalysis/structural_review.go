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
	complete               bool
	reason                 string
	types                  []typePart
	typeAliases            map[string]string
	semanticIssues         []semanticIssue
	semanticReasons        map[RuleID]string
	goNames                map[string]bool
	goErrorResults         map[string][]bool
	goConstrained          bool
	duplicateTokens        []metricToken
	duplicateTokenLimited  bool
	duplicateContent       string
	duplicateBoundaries    map[int]bool
	duplicateLiterals      []duplicateLiteral
	duplicateLiteralReason string
	style                  styleEvidence
}

type functionMetrics struct {
	owner, name, signature, fingerprint, parent string
	closure                                     bool
	position                                    Range
	values                                      map[RuleID]int
	bodyReason                                  string
	ruleReasons                                 map[RuleID]string
	branchIssues                                []branchIssue
	limitedSwitches                             map[string]bool
	booleanUnknown                              int
	booleanReferences                           []booleanParameterReference
	goBooleanParams                             []goBooleanParameter
	semanticIssues                              []semanticIssue
	duplicateBody                               branchSpan
	duplicateShape                              string
	duplicateSynthetic                          bool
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
	findings     []Finding
	fileReason   string
	symbolReason string
	ruleReasons  map[RuleID]string
}

func (result *structuralFileResult) limitRule(id RuleID, reason string) {
	if reason == "" {
		return
	}
	if result.ruleReasons == nil {
		result.ruleReasons = map[RuleID]string{}
	}
	if result.ruleReasons[id] == "" {
		result.ruleReasons[id] = reason
	}
}

func (s Selection) analyzeLanguage(ctx context.Context, policy Policy, language Language, parse func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error)) (map[string]structuralFileResult, error) {
	results := map[string]structuralFileResult{}
	ids := structuralRuleIDs()
	symbolsEnabled := slices.ContainsFunc(ids, func(id RuleID) bool { return id != MaxFileLines && policy.Rule(language, id).Enabled })
	symbolsEnabled = symbolsEnabled || branchesEnabled(policy, language) || semanticEnabled(policy, language, false)
	measureTypes := typesEnabled(policy, language)
	measureDuplicates := duplicatesEnabled(policy, language)
	measureStyle := styleEnabled(policy, language)
	if !policy.Rule(language, MaxFileLines).Enabled && !symbolsEnabled && !measureTypes && !measureDuplicates && !measureStyle && !semanticEnabled(policy, language, true) {
		return results, nil
	}
	for _, selected := range s.files {
		if selected.coverage.Language == language && selected.coverage.Status == "checked" {
			results[selected.coverage.Path] = structuralFileResult{}
		}
	}
	if len(results) == 0 {
		return results, nil
	}
	var before, after []analyzedSource
	base := map[string]sourceMetrics{}
	for i := range s.snapshot.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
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
					return nil, err
				}
				base[source.Path] = parsed
				before = append(before, analyzedSource{path: source.Path, language: language, metrics: parsed})
			}
		}
	}
	headPaths := map[string]bool{}
	for i := range s.snapshot.Files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		file := &s.snapshot.Files[i]
		fileLanguage, suffix := matchLanguage(file.NewPath)
		if file.Operation == "D" || fileLanguage != language || policy.sourceExclusion(file.NewPath, file.Head) != "" {
			continue
		}
		headPaths[file.NewPath] = true
		entry := analyzedSource{path: file.NewPath, language: language, hunks: file.Hunks}
		if file.Operation != "A" && file.Operation != "C" && policy.sourceExclusion(file.OldPath, file.Base) == "" {
			entry.predecessor = file.OldPath
			entry.baseUnavailable = !base[file.OldPath].complete
		}
		if file.Head == nil || file.HeadIsSymlink || file.IsBinary || file.IsLFS || file.IsSubmodule {
			// A surviving path with opaque content cannot prove an old declaration disappeared.
			after = append(after, entry)
			continue
		}
		parsed, exists := base[file.NewPath]
		if !exists || file.Base == nil || file.Base.Path != file.Head.Path || file.Base.Content != file.Head.Content {
			var err error
			parsed, err = parse(ctx, file.Head, suffix)
			if err != nil {
				return nil, err
			}
		}
		entry.metrics = parsed
		result, selected := results[file.NewPath]
		if selected {
			var reason string
			switch {
			case !parsed.complete:
				reason = parsed.reason
				if reason == "" {
					reason = string(language) + "_syntax_incomplete"
				}
			case entry.baseUnavailable:
				reason = string(language) + "_base_unavailable"
			default:
				entry.report = true
				var previous *int
				if entry.predecessor != "" {
					value := base[entry.predecessor].codeLines
					previous = &value
				}
				if finding, ok := structuralMetricFinding(MaxFileLines, policy.Rule(language, MaxFileLines), textLineRange(1, 1, 1), previous, parsed.codeLines); ok {
					result.findings = append(result.findings, finding)
				}
			}
			result.fileReason, result.symbolReason = reason, reason
			results[file.NewPath] = result
		}
		after = append(after, entry)
	}
	if language == Go && (semanticEnabled(policy, Go, false) || semanticEnabled(policy, Go, true)) {
		if policy.Rule(Go, IgnoredError).Enabled {
			resolveGoPackageDiscards(ctx, before)
			resolveGoPackageDiscards(ctx, after)
		}
		limitShadowedGoNames(ctx, before)
		limitShadowedGoNames(ctx, after)
		for _, prior := range before {
			base[prior.path] = prior.metrics
		}
	}
	if semanticEnabled(policy, language, true) {
		for _, entry := range after {
			if !entry.report {
				continue
			}
			prior := base[entry.predecessor]
			result := results[entry.path]
			result.compareSemantic(ctx, policy, language, prior.semanticIssues, entry.metrics.semanticIssues,
				func(id RuleID) string { return prior.semanticReasons[id] }, func(id RuleID) string { return entry.metrics.semanticReasons[id] }, nil)
			results[entry.path] = result
		}
	}
	if measureTypes || measureDuplicates || policy.Rule(language, MaxBooleanParameters).Enabled {
		if err := s.analyzeTypes(ctx, policy, language, parse, before, after, results); err != nil {
			return nil, err
		}
	}
	if !symbolsEnabled && !measureStyle {
		return results, nil
	}
	if language == Go && policy.Rule(Go, MaxBooleanParameters).Enabled {
		resolveGoBooleanParameters(ctx, before)
		resolveGoBooleanParameters(ctx, after)
	}
	for _, file := range s.snapshot.Files {
		if file.Operation == "C" && !headPaths[file.OldPath] && base[file.OldPath].complete {
			// A copy leaves its source behind, even if that source was omitted from the context.
			after = append(after, analyzedSource{path: file.OldPath, predecessor: file.OldPath, language: language, metrics: base[file.OldPath]})
			headPaths[file.OldPath] = true
		}
	}
	matches, err := matchFunctions(ctx, before, after)
	if err != nil {
		return nil, err
	}
	if measureStyle {
		// Synthetic fragments have no pinned digest and must bypass the snapshot cache.
		if err := compareStyle(ctx, policy, language, before, after, matches, structuralAdapters[language].parse, results); err != nil {
			return nil, err
		}
	}
	if !symbolsEnabled {
		return results, ctx.Err()
	}
	for _, match := range matches {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result := results[match.file]
		if match.ambiguous {
			result.symbolReason = string(language) + "_symbol_comparison_limited"
			results[match.file] = result
			continue
		}
		for _, id := range ids {
			rule := policy.Rule(language, id)
			if id == MaxFileLines || !rule.Enabled {
				continue
			}
			value, measured := match.function.values[id]
			if id == MaxBooleanParameters && measured && match.function.booleanUnknown > 0 {
				if value+match.function.booleanUnknown > rule.Threshold {
					result.limitRule(id, "boolean_parameter_type_unproven")
				}
				if value <= rule.Threshold {
					continue
				}
			}
			if !measured {
				reason := match.function.limitation(id)
				if reason == "" {
					reason = string(language) + "_metric_unavailable"
				}
				result.limitRule(id, reason)
				continue
			}
			var previous *int
			if match.before != nil {
				old, measured := match.before.values[id]
				if id == MaxBooleanParameters && match.before.booleanUnknown > 0 {
					if value > rule.Threshold && value > old {
						result.limitRule(id, "boolean_parameter_base_type_unproven")
					}
					if value <= old+match.before.booleanUnknown {
						continue
					}
				}
				if !measured {
					reason := match.before.limitation(id)
					if reason == "" {
						reason = string(language) + "_symbol_comparison_limited"
					}
					result.limitRule(id, reason)
					continue
				}
				previous = &old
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
			result.findings = append(result.findings, finding)
		}
		result.compareBranches(ctx, match, language, policy)
		var old functionMetrics
		if match.before != nil {
			old = *match.before
		}
		result.compareSemantic(ctx, policy, language, old.semanticIssues, match.function.semanticIssues, old.limitation, match.function.limitation, &match.function)
		results[match.file] = result
	}
	return results, ctx.Err()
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
