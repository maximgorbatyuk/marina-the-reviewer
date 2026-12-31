package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"sort"
	"strconv"
)

type branchCandidate struct {
	rule        RuleID
	key, local  string
	selection   string
	choice      string
	at, related branchSpan
	group       int
	arm         int
	unproven    bool
}

type branchIssue struct {
	rule              RuleID
	key, local        string
	selection         string
	choice            string
	position, related Range
	group             int
	arm               int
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
			Symbol: match.function.name, Range: issue.position, Message: branchMessages[issue.rule]}
		if issue.arm != 0 {
			finding.publicationCause = "redundant_arm:" + match.file + ":" + strconv.Itoa(issue.arm)
		}
		if finding.Symbol != "" || finding.DeclaringType != "" {
			finding.SymbolRange = &position
		}
		if issue.related != (Range{}) {
			finding.Related = []RelatedLocation{{Path: match.file, Range: issue.related}}
		}
		if issue.rule == NestedTernaryOperator {
			classifyTernaryPublication(&finding, issue, match.before)
		}
		result.findings = append(result.findings, finding)
	}
}

func (result *structuralFileResult) compareBranchRegions(ctx context.Context, before []functionMetrics, entry analyzedSource, policy Policy) {
	if len(entry.metrics.branchRegions) == 0 || !branchesEnabled(policy, entry.language) {
		return
	}
	pairing := symbolPairing{}
	prior := analyzedSource{path: entry.predecessor, language: entry.language}
	lines := symbolLineMap(ctx, entry.hunks, false)
	for i := range before {
		pairing.before = append(pairing.before, functionRef{file: &prior, function: &before[i], pairPath: prior.path, baseLine: before[i].position.StartLine})
	}
	for i := range entry.metrics.branchRegions {
		region := &entry.metrics.branchRegions[i]
		pairing.after = append(pairing.after, functionRef{file: &entry, function: region, pairPath: entry.predecessor,
			baseLine: projectSymbolLine(lines, region.position.StartLine)})
	}
	pairing.used = make([]bool, len(pairing.before))
	pairing.matched = make([]*functionMetrics, len(pairing.after))
	pairing.uncertain = make([]bool, len(pairing.after))
	pairing.match(ctx, branchRegionPosition, false)
	pairing.match(ctx, pinnedBody, false)
	pairing.match(ctx, pinnedSignature, false)
	pairing.markUncertain(ctx, pinnedSignature)
	for i, region := range entry.metrics.branchRegions {
		if ctx.Err() != nil {
			return
		}
		if pairing.uncertain[i] {
			for _, id := range branchRuleIDs() {
				if applicableBranchRule(entry.language, id) && policy.Rule(entry.language, id).Enabled {
					result.limitRule(id, "branch_region_comparison_limited")
				}
			}
			continue
		}
		result.compareBranches(ctx, functionMatch{file: entry.path, function: region, before: pairing.matched[i], branchLines: lines}, entry.language, policy)
	}
}

func branchRegionPosition(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedSignature(ref)
	key.line, key.column = ref.baseLine, ref.function.position.StartColumn
	return key, ok && key.line > 0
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
				findings = append(findings, branchCandidate{
					rule: NestedTernaryOperator, key: anchor + ":" + group.slot + ":" + inner, at: group.at,
					related: group.related, choice: b.ternaryChoice(group.actions),
				})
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
	conditionContext, emptyContext := b.ifContexts(arms)
	for _, arm := range arms {
		condition := b.key(arm.condition)
		if condition == "" {
			break
		}
		condition += ":" + arm.conditionShape
		if arm.condition.valid() {
			binding := condition + ":" + arm.conditionBinding
			key := binding + ":" + conditionContext
			previous, proven := stable[binding]
			switch {
			case proven && arm.stable:
				findings = append(findings, branchCandidate{
					rule: DuplicateConditions, key: key, local: binding, at: arm.condition, related: previous, arm: arm.body.start + 1,
				})
			case seen[binding]:
				limits[DuplicateConditions] = "condition_stability_unproven"
				findings = append(findings, branchCandidate{
					rule: DuplicateConditions, key: key, local: binding, at: arm.condition, unproven: true,
				})
			}
			seen[binding] = true
			switch {
			case !arm.stable:
				clear(stable)
			case !proven:
				stable[binding] = arm.condition
			}
		}
		if arm.empty && arm.body.valid() {
			findings = append(findings, branchCandidate{rule: EmptyConditionalBlock, key: condition + ":" + emptyContext, local: condition, at: arm.body})
		}
	}
	return b.bodyMatches(arms, "if", IdenticalBranches, findings)
}

func (b *branchBuilder) ifContexts(arms []branchArm) (condition, empty string) {
	empty = "-"
	if len(arms) <= 1 && !slices.ContainsFunc(arms, func(arm branchArm) bool { return arm.empty }) {
		return empty, empty
	}
	for _, adjacent := range arms {
		if !adjacent.empty && adjacent.body.valid() {
			empty = b.key(adjacent.body) + ":" + adjacent.bodyShape
			break
		}
	}
	last := arms[len(arms)-1]
	if !last.condition.valid() && !last.empty && last.body.valid() {
		return b.key(last.body) + ":" + last.bodyShape, empty
	}
	return empty, empty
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
			findings = append(findings, branchCandidate{rule: rule, key: key, local: local, selection: anchor, at: arm.body, group: previous.group, arm: redundantArm(rule, arm)})
		} else {
			seen[body] = earlierArm{branchCandidate: branchCandidate{rule: rule, key: key, local: local, selection: anchor, at: arm.body, group: arm.body.start + 1, arm: redundantArm(rule, arm)}}
		}
	}
	return findings
}

func redundantArm(rule RuleID, arm branchArm) int {
	if rule == IdenticalBranches && arm.body.valid() {
		return arm.body.start + 1
	}
	return 0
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
		issue.choice = candidate.choice
		issue.group, issue.arm, issue.unproven = candidate.group, candidate.arm, candidate.unproven
		*points = append(*points, metricPositionPoint{candidate.at.start, &issue.position.StartLine, &issue.position.StartColumn},
			metricPositionPoint{candidate.at.end, &issue.position.EndLine, &issue.position.EndColumn})
		if candidate.related.valid() {
			*points = append(*points, metricPositionPoint{candidate.related.start, &issue.related.StartLine, &issue.related.StartColumn},
				metricPositionPoint{candidate.related.end, &issue.related.EndLine, &issue.related.EndColumn})
		}
	}
}
