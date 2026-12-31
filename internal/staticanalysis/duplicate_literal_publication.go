package staticanalysis

import (
	"cmp"
	"context"
	"slices"
	"strings"
)

type literalProposal struct {
	cause, message string
	anchors        []int
	preferred      []int
	participants   []int
	related        []RelatedLocation
	priority       int
}

func reportLiteralGroups(
	ctx context.Context, rule RuleSettings, groups []*duplicateGroup, lineage *duplicateLineage,
	files []*duplicateFile, results map[string]structuralFileResult,
) {
	index := indexJavaLiteralPublication(ctx, files)
	for _, group := range groups {
		if ctx.Err() != nil {
			break
		}
		if len(group.after) < rule.Threshold {
			continue
		}
		budget := duplicateBudget{ctx: ctx, left: min(maxDuplicateComparisons, max(16384, 32*(len(group.before)+len(group.after))))}
		legacySurvived, matchedBase := duplicateMatchedOccurrences(ctx, DuplicateStringLiterals, group, lineage)
		reasons := literalNovelty(group, legacySurvived, matchedBase, lineage, &budget)
		var proposals []literalProposal
		if slices.Contains(reasons, "") {
			proposals = index.proposals(ctx, group, reasons, &budget)
			proposals = append(proposals, javaLiteralScenarioProposals(ctx, group, &budget)...)
		}
		if budget.left < 0 {
			for i := range reasons {
				if reasons[i] == "" {
					reasons[i] = "unverified_evidence"
					path := group.after[i].file.source.path
					result := results[path]
					result.limitRule(DuplicateStringLiterals, "duplicate_publication_comparison_limit")
					results[path] = result
				}
			}
		}
		selected, rejected := chooseLiteralProposals(group, reasons, proposals)
		reportLiteralGroup(rule, group, lineage, legacySurvived, reasons, selected, rejected, results)
	}
}

func literalNovelty(group *duplicateGroup, survived, matchedBase []bool, lineage *duplicateLineage, budget *duplicateBudget) []string {
	head := group.after
	reasons := make([]string, len(head))
	base := make(map[duplicateIdentity]int)
	next := make(map[duplicateIdentity]int)
	for _, old := range group.before {
		if key := literalNoveltyIdentity(old, lineage, false); key != (duplicateIdentity{}) {
			base[key]++
		}
	}
	for _, occurrence := range head {
		if key := literalNoveltyIdentity(occurrence, lineage, true); key != (duplicateIdentity{}) {
			next[key]++
		}
	}
	removed := make(map[duplicateIdentity]int)
	for i, old := range group.before {
		if !matchedBase[i] {
			if key := literalMoveIdentity(old, false); key != (duplicateIdentity{}) {
				removed[key]++
			}
		}
	}
	var candidates []int
	for i, occurrence := range head {
		file := occurrence.file
		key := literalNoveltyIdentity(occurrence, lineage, true)
		switch {
		case !file.source.report || survived[i]:
			reasons[i] = "unchanged_target"
		case file.source.predecessor != "" && projectSymbolLine(file.project, occurrence.position.StartLine) > 0:
			reasons[i] = "unchanged_target"
		case key != (duplicateIdentity{}) && base[key] >= next[key]:
			reasons[i] = "unchanged_target"
		case lineage.unverifiable(occurrence) || file.source.baseUnavailable:
			reasons[i] = "unverified_evidence"
		default:
			candidates = append(candidates, i)
		}
	}
	added := make(map[duplicateIdentity]int)
	for _, i := range candidates {
		if key := literalMoveIdentity(head[i], true); key != (duplicateIdentity{}) {
			added[key]++
		}
	}
	for _, i := range candidates {
		occurrence := head[i]
		key := literalMoveIdentity(occurrence, true)
		switch {
		case removed[key] > 0:
			reasons[i] = "moved_only"
			if removed[key] < added[key] {
				reasons[i] = "unverified_evidence"
			}
		case len(head) <= len(group.before):
			reasons[i] = literalReplacementReason(group, occurrence, matchedBase, lineage, budget)
		}
	}
	return reasons
}

func literalMoveIdentity(o duplicateOccurrence, head bool) duplicateIdentity {
	if o.file.source.language != Java {
		return duplicateIdentity{}
	}
	site := o.literal.java
	if site.owner == "" || site.slot == "" {
		return duplicateIdentity{}
	}
	path := o.file.source.path
	if head && o.file.source.predecessor != "" {
		path = o.file.source.predecessor
	}
	return duplicateIdentity{path: path, binding: site.owner + "\x00" + site.slot + "\x00" + site.payload}
}

func literalReplacementReason(group *duplicateGroup, next duplicateOccurrence, matched []bool, lineage *duplicateLineage, budget *duplicateBudget) string {
	uncertain := false
	for i, old := range group.before {
		if matched[i] {
			continue
		}
		if !budget.take() {
			return "unverified_evidence"
		}
		if equivalentLiteralMove(old, next, lineage) {
			return "moved_only"
		}
		a, b := old.literal.java, next.literal.java
		uncertain = uncertain || a.slot == "" || b.slot == "" || a.role == b.role
	}
	if uncertain {
		return "unverified_evidence"
	}
	return ""
}

func equivalentLiteralMove(old, next duplicateOccurrence, lineage *duplicateLineage) bool {
	if base := old.callable(); base != nil {
		if pair := lineage.matches[next.callable()]; pair != nil && !pair.uncertain && pair.prior == base {
			return true
		}
	}
	a, b := old.literal.java, next.literal.java
	if a.owner != "" && a.owner == b.owner && (a.slot == b.slot || (a.slot != "" && b.slot != "" &&
		a.member == b.member && old.file.source.path == next.file.source.predecessor)) {
		return true
	}
	if old.file.source.language == Java {
		return false
	}
	original, _, _ := strings.Cut(old.binding, "\x00")
	replacement, _, _ := strings.Cut(next.binding, "\x00")
	return original != "" && original == replacement
}

func literalNoveltyIdentity(o duplicateOccurrence, lineage *duplicateLineage, head bool) duplicateIdentity {
	site := o.literal.java
	if site.slot == "" {
		return duplicateIdentity{}
	}
	owner := o.callable()
	if head && owner != nil {
		match := lineage.matches[owner]
		if match == nil || match.uncertain || match.prior == nil {
			return duplicateIdentity{}
		}
		owner = match.prior
	}
	slot := site.owner + "\x00" + site.member + "\x00" + site.slot
	if owner != nil {
		return duplicateIdentity{scope: owner, binding: site.slot}
	}
	path := o.file.source.path
	if head && o.file.source.predecessor != "" {
		path = o.file.source.predecessor
	}
	return duplicateIdentity{path: path, binding: slot}
}

func chooseLiteralProposals(
	group *duplicateGroup, reasons []string, proposals []literalProposal,
) (selected map[int]literalProposal, rejected map[int]bool) {
	selected = map[int]literalProposal{}
	rejected = map[int]bool{}
	used := map[string]bool{}
	slices.SortStableFunc(proposals, func(a, b literalProposal) int {
		return cmp.Or(cmp.Compare(b.priority, a.priority), cmp.Compare(a.cause, b.cause))
	})
	for _, proposal := range proposals {
		representative := -1
		for _, i := range proposal.anchors {
			if _, exists := selected[i]; exists {
				// A matched pair can support another independent cause.
				continue
			}
			if reasons[i] != "" {
				continue
			}
			if representative < 0 || compareLiteralProposalLocations(group, proposal, i, representative) < 0 {
				representative = i
			}
		}
		if representative < 0 || used[proposal.cause] {
			continue
		}
		used[proposal.cause] = true
		selected[representative] = proposal
		for _, i := range proposal.participants {
			rejected[i] = true
		}
		for _, i := range proposal.anchors {
			if i != representative {
				rejected[i] = true
			}
		}
	}
	return selected, rejected
}

func compareLiteralProposalLocations(group *duplicateGroup, proposal literalProposal, a, b int) int {
	if prefersA, prefersB := slices.Contains(proposal.preferred, a), slices.Contains(proposal.preferred, b); prefersA != prefersB {
		if prefersA {
			return -1
		}
		return 1
	}
	return compareRelatedLocations(literalLocation(group.after[a]), literalLocation(group.after[b]))
}

func reportLiteralGroup(
	rule RuleSettings, group *duplicateGroup, lineage *duplicateLineage, survived []bool, reasons []string,
	selected map[int]literalProposal, rejected map[int]bool, results map[string]structuralFileResult,
) {
	const id = DuplicateStringLiterals
	first := 0
	for i, occurrence := range group.after {
		if survived[i] || !occurrence.file.source.report {
			first = i
			break
		}
	}
	for i, occurrence := range group.after {
		proposal, publish := selected[i]
		if !publish && (i == first || survived[i] || !occurrence.file.source.report) {
			continue
		}
		path := occurrence.file.source.path
		result := results[path]
		if lineage.unverifiable(occurrence) {
			result.limitRule(id, "duplicate_base_comparison_limited")
			results[path] = result
			continue
		}
		finding := duplicateFinding(id, rule, group, occurrence, lineage.opaqueBase)
		reason := reasons[i]
		if reason == "" {
			reason = "low_actionability"
			if rejected[i] {
				reason = "duplicate_cause"
			}
		}
		finding.Publication = &Publication{InlineEligible: publish}
		if publish {
			finding.Message = proposal.message
			finding.publicationCause = proposal.cause
			finding.Related = literalProposalRelated(group, proposal, i)
			finding.retainStringDuplicateAnchor(literalLocation(group.after[first]))
		} else {
			finding.Publication.SuppressionReason = reason
			finding.Related = []RelatedLocation{literalLocation(group.after[first])}
		}
		result.findings = append(result.findings, finding)
		results[path] = result
	}
}

func literalProposalRelated(group *duplicateGroup, proposal literalProposal, representative int) []RelatedLocation {
	primary := literalLocation(group.after[representative])
	related := slices.Clone(proposal.related)
	for _, anchor := range proposal.anchors {
		related = append(related, literalLocation(group.after[anchor]))
	}
	related = slices.DeleteFunc(related, func(other RelatedLocation) bool { return other == primary })
	slices.SortFunc(related, compareRelatedLocations)
	return slices.Compact(related)
}

func literalLocation(o duplicateOccurrence) RelatedLocation {
	return RelatedLocation{Path: o.file.source.path, Range: o.position}
}
