package staticanalysis

import (
	"context"
	"slices"
)

const maxSemanticFactsPerScope = 4096

type semanticFact struct {
	rule         RuleID
	span         branchSpan
	key, message string
	predeclared  string
	discard      *goDiscard
}

type semanticIssue struct {
	rule         RuleID
	position     Range
	key, message string
	predeclared  string
	discard      *goDiscard
}

type semanticEvidence struct {
	facts   []semanticFact
	reasons map[RuleID]string
}

func (e *semanticEvidence) record(rule RuleID, span branchSpan, key, message string) {
	if len(e.facts) >= maxSemanticFactsPerScope {
		e.limitRule(rule, "semantic_finding_limit")
		return
	}
	if !span.valid() {
		e.limitRule(rule, "invalid_syntax_range")
		return
	}
	e.facts = append(e.facts, semanticFact{rule: rule, span: span, key: key, message: message})
}

func (e *semanticEvidence) recordPredeclared(rule RuleID, span branchSpan, key, message, name string) {
	count := len(e.facts)
	e.record(rule, span, key, message)
	if len(e.facts) > count {
		e.facts[count].predeclared = name
	}
}

func (e *semanticEvidence) limitRule(rule RuleID, reason string) {
	if reason == "" {
		return
	}
	if e.reasons == nil {
		e.reasons = map[RuleID]string{}
	}
	if e.reasons[rule] == "" {
		e.reasons[rule] = reason
	}
}

func (e *semanticEvidence) relocate(offset func(int) int) {
	for i := range e.facts {
		span := &e.facts[i].span
		span.start, span.end = offset(span.start), offset(span.end)
	}
}

func (e *semanticEvidence) addPositions(size int, points *[]metricPositionPoint) []semanticIssue {
	issues := make([]semanticIssue, len(e.facts))
	count := 0
	for _, fact := range e.facts {
		if !fact.span.valid() || fact.span.end > size {
			e.limitRule(fact.rule, "invalid_syntax_range")
			continue
		}
		issue := &issues[count]
		issue.rule, issue.key, issue.message, issue.predeclared, issue.discard = fact.rule, fact.key, fact.message, fact.predeclared, fact.discard
		at := &issue.position
		*points = append(*points, metricPositionPoint{fact.span.start, &at.StartLine, &at.StartColumn},
			metricPositionPoint{fact.span.end, &at.EndLine, &at.EndColumn})
		count++
	}
	return issues[:count]
}

func finishSemanticEvidence(ctx context.Context, source string, evidence semanticEvidence) ([]semanticIssue, map[RuleID]string, error) {
	var points []metricPositionPoint
	issues := evidence.addPositions(len(source), &points)
	return issues, evidence.reasons, assignMetricPositions(ctx, source, points)
}

func addSemanticSite(sourceSize int, evidence *semanticEvidence, function *functionMetrics, points *[]metricPositionPoint) {
	function.semanticIssues = evidence.addPositions(sourceSize, points)
	if len(evidence.reasons) != 0 {
		if function.ruleReasons == nil {
			function.ruleReasons = map[RuleID]string{}
		}
		for id, reason := range evidence.reasons {
			function.ruleReasons[id] = reason
		}
	}
}

func semanticApplicable(language Language, id RuleID) bool {
	return id != IgnoredError || language == Go
}

func semanticEnabled(policy Policy, language Language, atFile bool) bool {
	return slices.ContainsFunc(semanticRuleIDs(), func(id RuleID) bool {
		return semanticScope(id, atFile) && semanticApplicable(language, id) && policy.Rule(language, id).Enabled
	})
}

func semanticScope(id RuleID, atFile bool) bool {
	return id == IgnoredError || (id == UnusedImport) == atFile
}

type semanticRevision struct {
	issues     []semanticIssue
	limitation func(RuleID) string
}

func (a languageAnalysis) compareSemantic(
	ctx context.Context, result *structuralFileResult, base, head semanticRevision, symbol *functionMetrics,
) {
	a.limitSemanticComparison(result, base, head, symbol != nil)
	previous, unresolvedDiscards := indexSemanticOccurrences(base.issues)
	for _, issue := range head.issues {
		if ctx.Err() != nil {
			return
		}
		setting := a.policy.Rule(a.language, issue.rule)
		if !setting.Enabled || !semanticApplicable(a.language, issue.rule) ||
			semanticBaseUncertain(issue.rule, base.limitation(issue.rule)) || issue.unresolvedDiscard() {
			continue
		}
		key := branchIssueKey{issue.rule, issue.key}
		if previous[key] > 0 {
			previous[key]--
			continue
		}
		if consumeUnresolvedDiscard(unresolvedDiscards, issue.discard) {
			continue
		}
		if len(result.findings) >= maxAnalyzerFindingsPerFile {
			result.limitRule(issue.rule, "semantic_finding_limit")
			continue
		}
		finding := Finding{RuleID: issue.rule, Severity: setting.Severity, Range: issue.position, Message: issue.message}
		if symbol != nil {
			finding.DeclaringType, finding.Symbol, finding.SymbolRange = symbol.owner, symbol.name, &symbol.position
		}
		result.findings = append(result.findings, finding)
	}
}

func indexSemanticOccurrences(issues []semanticIssue) (map[branchIssueKey]int, map[string][]*goDiscard) {
	previous := map[branchIssueKey]int{}
	unresolvedDiscards := map[string][]*goDiscard{}
	for _, issue := range issues {
		if issue.unresolvedDiscard() {
			call := issue.discard.call
			unresolvedDiscards[call] = append(unresolvedDiscards[call], issue.discard)
			continue
		}
		previous[branchIssueKey{issue.rule, issue.key}]++
	}
	return previous, unresolvedDiscards
}

func (issue semanticIssue) unresolvedDiscard() bool {
	return issue.discard != nil && issue.discard.pending
}

func consumeUnresolvedDiscard(discarded map[string][]*goDiscard, current *goDiscard) bool {
	if current == nil {
		return false
	}
	oldDiscards := discarded[current.call]
	index := slices.IndexFunc(oldDiscards, func(old *goDiscard) bool {
		return old.width == 0 || slices.ContainsFunc(current.slots, func(slot int) bool {
			return slices.Contains(old.slots, slot)
		})
	})
	if index < 0 {
		return false
	}
	discarded[current.call] = slices.Delete(oldDiscards, index, index+1)
	return true
}

func (a languageAnalysis) limitSemanticComparison(
	result *structuralFileResult, base, head semanticRevision, withinSymbol bool,
) {
	for _, id := range semanticRuleIDs() {
		if withinSymbol && !semanticScope(id, false) ||
			!semanticApplicable(a.language, id) || !a.policy.Rule(a.language, id).Enabled {
			continue
		}
		headReason, baseReason := head.limitation(id), base.limitation(id)
		result.limitRule(id, headReason)
		uncertainGoImport := a.language == Go && id == UnusedImport && baseReason == "go_import_reference_unproven"
		if uncertainGoImport && headReason == "" && !slices.ContainsFunc(head.issues, isUnusedImport) {
			// A fully checked Head has no unused import that could match an uncertain Base import.
			continue
		}
		result.limitRule(id, baseReason)
	}
}

func isUnusedImport(issue semanticIssue) bool {
	return issue.rule == UnusedImport
}

func semanticBaseUncertain(id RuleID, reason string) bool {
	if id == IgnoredError && (reason == "ignored_error_result_unverified" || reason == externalGoErrorType) {
		return false
	}
	if id == UnusedImport {
		switch reason {
		case "java_import_scope_unresolved", "java_wildcard_package_unresolved", "java_static_wildcard_members_unresolved",
			"csharp_import_scope_unresolved", "go_dot_import_unproven":
			return false
		}
	}
	return reason != ""
}
