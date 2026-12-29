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

func (r *structuralFileResult) compareSemantic(ctx context.Context, policy Policy, language Language, before, after []semanticIssue,
	oldLimit, limit func(RuleID) string, symbol *functionMetrics) {
	for _, id := range semanticRuleIDs() {
		if symbol != nil && !semanticScope(id, false) || !semanticApplicable(language, id) || !policy.Rule(language, id).Enabled {
			continue
		}
		r.limitRule(id, limit(id))
		r.limitRule(id, oldLimit(id))
	}
	previous := map[branchIssueKey]int{}
	unresolvedDiscards := map[string][]*goDiscard{}
	for _, issue := range before {
		if issue.discard != nil && issue.discard.pending {
			unresolvedDiscards[issue.discard.call] = append(unresolvedDiscards[issue.discard.call], issue.discard)
			continue
		}
		previous[branchIssueKey{issue.rule, issue.key}]++
	}
	for _, issue := range after {
		if ctx.Err() != nil {
			return
		}
		setting := policy.Rule(language, issue.rule)
		if !setting.Enabled || !semanticApplicable(language, issue.rule) || semanticBaseUncertain(issue.rule, oldLimit(issue.rule)) {
			continue
		}
		if issue.discard != nil && issue.discard.pending {
			continue
		}
		key := branchIssueKey{issue.rule, issue.key}
		if previous[key] > 0 {
			previous[key]--
			continue
		}
		if discard := issue.discard; discard != nil {
			oldDiscards := unresolvedDiscards[discard.call]
			if i := slices.IndexFunc(oldDiscards, func(old *goDiscard) bool {
				return old.width == 0 || slices.ContainsFunc(discard.slots, func(slot int) bool { return slices.Contains(old.slots, slot) })
			}); i >= 0 {
				unresolvedDiscards[discard.call] = slices.Delete(oldDiscards, i, i+1)
				continue
			}
		}
		if len(r.findings) >= maxAnalyzerFindingsPerFile {
			r.limitRule(issue.rule, "semantic_finding_limit")
			continue
		}
		finding := Finding{RuleID: issue.rule, Severity: setting.Severity, Range: issue.position, Message: issue.message}
		if symbol != nil {
			finding.DeclaringType, finding.Symbol, finding.SymbolRange = symbol.owner, symbol.name, &symbol.position
		}
		r.findings = append(r.findings, finding)
	}
}

func semanticBaseUncertain(id RuleID, reason string) bool {
	if id == IgnoredError && reason == "ignored_error_result_unverified" {
		return false
	}
	if id == UnusedImport {
		switch reason {
		case "java_import_scope_unresolved", "csharp_import_scope_unresolved", "go_dot_import_unproven":
			return false
		}
	}
	return reason != ""
}
