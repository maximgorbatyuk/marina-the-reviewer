package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strconv"
)

const (
	maxBranchGroupsPerFunction = 4096
	maxBranchTokensPerFile     = 1 << 18
	maxBranchBytesPerFile      = 16 << 20
)

type branchSpan struct{ start, end int }

func (s branchSpan) valid() bool { return s.start >= 0 && s.end > s.start }

type branchArm struct {
	condition, body             branchSpan
	stable, empty, fallsThrough bool
	conditionShape, bodyShape   string
}

type branchGroup struct {
	rule                        RuleID
	anchor, detail, at, related branchSpan
	slot                        string
	arms                        []branchArm
}

type branchEvidence struct {
	groups          []branchGroup
	limitedSwitches []branchSpan
	ruleReasons     map[RuleID]string
	limited         bool
}

func (e *branchEvidence) limitRule(id RuleID, reason string) {
	if e.ruleReasons == nil {
		e.ruleReasons = map[RuleID]string{}
	}
	e.ruleReasons[id] = reason
}

func (e *branchEvidence) add(group branchGroup) {
	if len(e.groups) >= maxBranchGroupsPerFunction {
		e.limited = true
		return
	}
	e.groups = append(e.groups, group)
}

func (e *branchEvidence) ifChain(arms []branchArm) {
	if len(arms) > 0 {
		e.add(branchGroup{rule: DuplicateConditions, anchor: arms[0].condition, arms: slices.Clone(arms)})
	}
}

func (e *branchEvidence) switchCases(selector branchSpan, arms []branchArm) {
	if len(arms) > 1 {
		e.add(branchGroup{rule: DuplicateSwitchCases, anchor: selector, arms: slices.Clone(arms)})
	}
}

func (e *branchEvidence) limitedSwitch(selector branchSpan) {
	if !selector.valid() || len(e.limitedSwitches) >= maxBranchGroupsPerFunction {
		e.limitRule(DuplicateSwitchCases, "rust_conditional_compilation")
		return
	}
	e.limitedSwitches = append(e.limitedSwitches, selector)
}

func (e *branchEvidence) emptyCatch(header, body, tryBody branchSpan) {
	e.add(branchGroup{rule: EmptyCatch, anchor: header, detail: tryBody, at: body})
}

func (e *branchEvidence) nestedTernary(outerCondition, innerCondition, outer, inner, outerAlternative branchSpan) {
	slot := "consequence"
	if inner.start >= outerCondition.start && inner.end <= outerCondition.end {
		slot = "condition"
	} else if outerAlternative.valid() && inner.start >= outerAlternative.start {
		slot = "alternative"
	}
	e.add(branchGroup{rule: NestedTernaryOperator, anchor: outerCondition, detail: innerCondition, at: inner, related: outer, slot: slot})
}

func (e *branchEvidence) relocate(offset func(int) int) {
	move := func(span *branchSpan) {
		if span.valid() {
			span.start, span.end = offset(span.start), offset(span.end)
		}
	}
	for i := range e.groups {
		group := &e.groups[i]
		move(&group.anchor)
		move(&group.detail)
		move(&group.at)
		move(&group.related)
		for j := range group.arms {
			move(&group.arms[j].condition)
			move(&group.arms[j].body)
		}
	}
	for i := range e.limitedSwitches {
		move(&e.limitedSwitches[i])
	}
}

type branchCandidate struct {
	rule        RuleID
	key, local  string
	selection   string
	at, related branchSpan
	group       int
	unproven    bool
}

type branchIssue struct {
	rule              RuleID
	key, local        string
	selection         string
	position, related Range
	group             int
	unproven          bool
}

func applicableBranchRule(language Language, rule RuleID) bool {
	return (language != Go && language != Rust) || (rule != EmptyCatch && rule != NestedTernaryOperator)
}

func branchesEnabled(policy Policy, language Language) bool {
	return slices.ContainsFunc(branchRuleIDs(), func(id RuleID) bool {
		return applicableBranchRule(language, id) && policy.Rule(language, id).Enabled
	})
}

func (result *structuralFileResult) compareBranches(ctx context.Context, match functionMatch, language Language, policy Policy) {
	previous := map[branchIssueKey]int{}
	placed := map[branchPlacement]branchIssueKey{}
	for _, id := range branchRuleIDs() {
		if !applicableBranchRule(language, id) || !policy.Rule(language, id).Enabled {
			continue
		}
		result.limitRule(id, match.function.limitation(id))
		if match.before != nil {
			result.limitRule(id, match.before.limitation(id))
		}
	}
	if match.before != nil {
		for _, issue := range match.before.branchIssues {
			key := branchIssueKey{issue.rule, issue.key}
			previous[key]++
			if issue.local != "" && match.branchLines != nil {
				placed[branchPlacement{issue.rule, issue.local, issue.position.StartLine, issue.position.StartColumn}] = key
			}
		}
	}
	if policy.Rule(language, DuplicateSwitchCases).Enabled && (len(match.function.limitedSwitches) != 0 ||
		match.before != nil && len(match.before.limitedSwitches) != 0) {
		result.limitRule(DuplicateSwitchCases, "rust_conditional_compilation")
	}
	unchanged := map[int]bool{}
	for i, issue := range match.function.branchIssues {
		if ctx.Err() != nil {
			return
		}
		if issue.local == "" || match.branchLines == nil {
			continue
		}
		baseLine := projectSymbolLine(match.branchLines, issue.position.StartLine)
		place := branchPlacement{issue.rule, issue.local, baseLine, issue.position.StartColumn}
		if key, ok := placed[place]; ok && previous[key] > 0 {
			previous[key]--
			unchanged[i] = true
			delete(placed, place)
		}
	}
	anchors, survivors := map[int]Range{}, map[int]bool{}
	var newIssues []branchIssue
	for i, issue := range match.function.branchIssues {
		if ctx.Err() != nil {
			return
		}
		settings := policy.Rule(language, issue.rule)
		if !settings.Enabled || !applicableBranchRule(language, issue.rule) {
			continue
		}
		if match.before != nil {
			if reason := match.before.limitation(issue.rule); reason != "" && reason != "condition_stability_unproven" {
				continue
			}
			if issue.rule == DuplicateSwitchCases && match.before.limitedSwitches[issue.selection] {
				continue
			}
		}
		key := branchIssueKey{issue.rule, issue.key}
		if issue.group != 0 && anchors[issue.group] == (Range{}) {
			anchors[issue.group] = issue.position
		}
		if unchanged[i] || previous[key] > 0 {
			if !unchanged[i] {
				previous[key]--
			}
			if issue.group != 0 && !survivors[issue.group] {
				anchors[issue.group], survivors[issue.group] = issue.position, true
			}
			continue
		}
		if !issue.unproven {
			newIssues = append(newIssues, issue)
		}
	}
	for _, issue := range newIssues {
		if issue.group != 0 {
			issue.related = anchors[issue.group]
			if issue.position == issue.related {
				continue
			}
		}
		if len(result.findings) >= maxAnalyzerFindingsPerFile {
			result.symbolReason = string(language) + "_finding_limit"
			return
		}
		position := match.function.position
		finding := Finding{RuleID: issue.rule, Severity: policy.Rule(language, issue.rule).Severity, DeclaringType: match.function.owner,
			Symbol: match.function.name, Range: issue.position, SymbolRange: &position, Message: branchMessages[issue.rule]}
		if issue.related != (Range{}) {
			finding.Related = []RelatedLocation{{Path: match.file, Range: issue.related}}
		}
		result.findings = append(result.findings, finding)
	}
}

type branchIssueKey struct {
	rule RuleID
	key  string
}

type branchPlacement struct {
	rule         RuleID
	local        string
	line, column int
}

var branchMessages = map[RuleID]string{
	DuplicateConditions:   "This condition repeats an earlier stable condition in the same chain",
	IdenticalBranches:     "This conditional branch has the same code as another branch",
	DuplicateSwitchCases:  "This selection branch has the same code as another branch",
	EmptyCatch:            "This catch block contains no executable instructions",
	EmptyConditionalBlock: "This conditional branch contains no executable instructions",
	NestedTernaryOperator: "This ternary operator is nested inside another ternary operator",
}

type branchBuilder struct {
	ctx        context.Context
	source     string
	tokens     []metricToken
	cache      map[branchSpan]string
	usedTokens int
	usedBytes  int
	limited    bool
}

func (b *branchBuilder) key(span branchSpan) string {
	return b.keyIgnoring(span, branchSpan{})
}

func (b *branchBuilder) keyIgnoring(span, skip branchSpan) string {
	if span == (branchSpan{}) {
		return "-"
	}
	if !skip.valid() {
		if key, ok := b.cache[span]; ok {
			return key
		}
	}
	if !span.valid() || span.end > len(b.source) {
		b.limited = true
		return ""
	}
	start := sort.Search(len(b.tokens), func(i int) bool { return b.tokens[i].start >= span.start })
	digest := sha256.New()
	for _, token := range b.tokens[start:] {
		if token.start >= span.end {
			break
		}
		if token.end <= token.start || token.end > span.end || b.ctx.Err() != nil {
			b.limited = true
			return ""
		}
		value := token.spelling
		if value == "" {
			value = b.source[token.start:token.end]
		}
		b.usedTokens++
		b.usedBytes += len(value)
		if b.usedTokens > maxBranchTokensPerFile || b.usedBytes > maxBranchBytesPerFile {
			b.limited = true
			return ""
		}
		if skip.valid() && token.start >= skip.start && token.end <= skip.end {
			if token.start == skip.start {
				writeMetricHashToken(digest, "nested", "")
			}
			continue
		}
		writeMetricHashToken(digest, strconv.Itoa(len(value)), value)
	}
	key := hex.EncodeToString(digest.Sum(nil))
	if !skip.valid() {
		if b.cache == nil {
			b.cache = map[branchSpan]string{}
		}
		b.cache[span] = key
	}
	return key
}

func (b *branchBuilder) findings(evidence branchEvidence) ([]branchCandidate, map[RuleID]string) {
	var findings []branchCandidate
	limits := evidence.ruleReasons
	if limits == nil {
		limits = map[RuleID]string{}
	}
	for _, group := range evidence.groups {
		if b.limited || b.ctx.Err() != nil {
			break
		}
		switch group.rule {
		case DuplicateConditions:
			findings = b.ifFindings(group.arms, findings, limits)
		case DuplicateSwitchCases:
			if anchor := b.key(group.anchor); anchor != "" {
				findings = b.bodyMatches(group.arms, anchor, DuplicateSwitchCases, findings)
			}
		case EmptyCatch:
			anchor, context := b.key(group.anchor), b.key(group.detail)
			if anchor != "" && context != "" && group.at.valid() {
				findings = append(findings, branchCandidate{rule: EmptyCatch, key: anchor + ":" + context, local: anchor, at: group.at})
			}
		case NestedTernaryOperator:
			var skip branchSpan
			if group.slot == "condition" {
				skip = group.at
			}
			anchor, inner := b.keyIgnoring(group.anchor, skip), b.key(group.detail)
			if anchor != "" && inner != "" && group.at.valid() && group.related.valid() {
				findings = append(findings, branchCandidate{rule: NestedTernaryOperator, key: anchor + ":" + group.slot + ":" + inner, at: group.at, related: group.related})
			}
		}
	}
	if b.limited || evidence.limited {
		for _, id := range branchRuleIDs() {
			limits[id] = "branch_comparison_limit"
		}
	}
	return findings, limits
}

func (b *branchBuilder) ifFindings(arms []branchArm, findings []branchCandidate, limits map[RuleID]string) []branchCandidate {
	seen := map[string]bool{}
	stable := map[string]branchSpan{}
	conditionContext, emptyContext := "-", "-"
	if len(arms) > 1 || slices.ContainsFunc(arms, func(arm branchArm) bool { return arm.empty }) {
		for _, adjacent := range arms {
			if !adjacent.empty && adjacent.body.valid() {
				emptyContext = b.key(adjacent.body) + ":" + adjacent.bodyShape
				break
			}
		}
		last := arms[len(arms)-1]
		if !last.condition.valid() && !last.empty && last.body.valid() {
			conditionContext = b.key(last.body) + ":" + last.bodyShape
		} else {
			conditionContext = emptyContext
		}
	}
	for _, arm := range arms {
		condition := b.key(arm.condition)
		if condition == "" {
			break
		}
		condition += ":" + arm.conditionShape
		key := condition + ":" + conditionContext
		if arm.condition.valid() {
			previous, proven := stable[condition]
			switch {
			case proven && arm.stable:
				findings = append(findings, branchCandidate{rule: DuplicateConditions, key: key, local: condition, at: arm.condition, related: previous})
			case seen[condition]:
				limits[DuplicateConditions] = "condition_stability_unproven"
				findings = append(findings, branchCandidate{rule: DuplicateConditions, key: key, local: condition, at: arm.condition, unproven: true})
			}
			seen[condition] = true
			if !arm.stable {
				clear(stable)
			} else if !proven {
				stable[condition] = arm.condition
			}
		}
		if arm.empty && arm.body.valid() {
			findings = append(findings, branchCandidate{rule: EmptyConditionalBlock, key: condition + ":" + emptyContext, local: condition, at: arm.body})
		}
	}
	return b.bodyMatches(arms, "if", IdenticalBranches, findings)
}

func (b *branchBuilder) bodyMatches(arms []branchArm, anchor string, rule RuleID, findings []branchCandidate) []branchCandidate {
	if len(arms) < 2 {
		return findings
	}
	type earlierArm struct {
		branchCandidate
		recorded bool
	}
	seen := map[string]earlierArm{}
	bodies := make([]string, len(arms))
	first, second := "", ""
	for i, arm := range arms {
		if b.limited || b.ctx.Err() != nil {
			break
		}
		if !arm.body.valid() || arm.empty || arm.fallsThrough {
			continue
		}
		body := b.key(arm.body)
		if body == "" {
			break
		}
		body += ":" + arm.bodyShape
		bodies[i] = body
		switch {
		case first == "" || body < first:
			first, second = body, first
		case body != first && (second == "" || body < second):
			second = body
		}
	}
	for i, body := range bodies {
		if b.limited || b.ctx.Err() != nil {
			break
		}
		if body == "" {
			continue
		}
		arm := arms[i]
		label := b.key(arm.condition)
		if label == "" {
			break
		}
		// A distinct body separates equivalent members in independent selections.
		context := first
		if context == body {
			context = second
		}
		local := anchor + ":" + body + ":" + label + ":" + arm.conditionShape
		key := local + ":" + context
		if previous, exists := seen[body]; exists {
			if !previous.recorded {
				findings = append(findings, previous.branchCandidate)
				previous.recorded = true
				seen[body] = previous
			}
			findings = append(findings, branchCandidate{rule: rule, key: key, local: local, selection: anchor, at: arm.body, group: previous.group})
		} else {
			seen[body] = earlierArm{branchCandidate: branchCandidate{rule: rule, key: key, local: local, selection: anchor, at: arm.body, group: arm.body.start + 1}}
		}
	}
	return findings
}

func (b *branchBuilder) assign(evidence branchEvidence, function *functionMetrics, points *[]metricPositionPoint) {
	candidates, limits := b.findings(evidence)
	if len(evidence.limitedSwitches) != 0 {
		function.limitedSwitches = map[string]bool{}
		for _, selector := range evidence.limitedSwitches {
			if key := b.key(selector); key != "" {
				function.limitedSwitches[key] = true
			} else {
				limits[DuplicateSwitchCases] = "branch_comparison_limit"
				break
			}
		}
	}
	candidates = slices.DeleteFunc(candidates, func(candidate branchCandidate) bool {
		invalid := candidate.at.end > len(b.source) || candidate.related.end > len(b.source)
		if invalid {
			limits[candidate.rule] = "invalid_syntax_range"
		}
		return invalid
	})
	if len(limits) != 0 {
		if function.ruleReasons == nil {
			function.ruleReasons = map[RuleID]string{}
		}
		for id, reason := range limits {
			function.ruleReasons[id] = reason
		}
	}
	function.branchIssues = make([]branchIssue, len(candidates))
	for i, candidate := range candidates {
		issue := &function.branchIssues[i]
		issue.rule, issue.key, issue.local, issue.selection = candidate.rule, candidate.key, candidate.local, candidate.selection
		issue.group, issue.unproven = candidate.group, candidate.unproven
		*points = append(*points, metricPositionPoint{candidate.at.start, &issue.position.StartLine, &issue.position.StartColumn},
			metricPositionPoint{candidate.at.end, &issue.position.EndLine, &issue.position.EndColumn})
		if candidate.related.valid() {
			*points = append(*points, metricPositionPoint{candidate.related.start, &issue.related.StartLine, &issue.related.StartColumn},
				metricPositionPoint{candidate.related.end, &issue.related.EndLine, &issue.related.EndColumn})
		}
	}
}
