package staticanalysis

import (
	"context"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type duplicateComparison struct {
	analysis languageAnalysis
	files    [2][]*duplicateFile
	powers   []uint64
	lineage  *duplicateLineage
	limits   map[RuleID]string
	details  map[RuleID][]RuleLimitation
}

func (sources typeSources) compareDuplicates(ctx context.Context, a languageAnalysis) {
	includeLiterals := a.policy.Rule(a.language, DuplicateStringLiterals).Enabled
	indexed := indexDuplicateSources(ctx, a.language, sources.files, includeLiterals)
	comparison := duplicateComparison{
		analysis: a, files: indexed.files,
		powers: duplicatePowers(), limits: map[RuleID]string{}, details: map[RuleID][]RuleLimitation{},
	}
	gaps := len(sources.gaps[review.Base])+len(sources.gaps[review.Head]) != 0
	if gaps || indexed.incomplete {
		reason := firstDuplicateReason(indexed.codeLimit, "duplicate_context_incomplete")
		comparison.limits[DuplicateMethods] = reason
		comparison.limits[DuplicateCodeBlocks] = reason
	}
	if gaps || indexed.literalMissing {
		comparison.limits[DuplicateStringLiterals] = "duplicate_context_incomplete"
	}
	for rev, paths := range sources.gaps {
		for _, path := range paths {
			detail := duplicateSourceLimitation(path, review.Revision(rev), "duplicate_source_unavailable")
			indexed.codeDetails = appendDuplicateLimitation(indexed.codeDetails, detail)
			indexed.literalDetails = appendDuplicateLimitation(indexed.literalDetails, detail)
		}
	}
	comparison.details[DuplicateMethods] = indexed.codeDetails
	comparison.details[DuplicateCodeBlocks] = indexed.codeDetails
	comparison.details[DuplicateStringLiterals] = indexed.literalDetails
	comparison.lineage = pairDuplicateCallables(ctx, indexed.files, sources.changedBase, comparison.powers)
	methodBodies := comparison.reportMethods(ctx)
	comparison.reportBlocks(ctx, methodBodies)
	comparison.reportStrings(ctx, indexed, sources.changedBase)
	comparison.applyLimits()
}

func (c duplicateComparison) reportMethods(ctx context.Context) map[*duplicateFile][]duplicateOccurrence {
	a := c.analysis
	rule := a.policy.Rule(a.language, DuplicateMethods)
	if !rule.Enabled {
		return nil
	}
	budget := duplicateBudget{ctx: ctx, left: maxDuplicateComparisons}
	before, after := c.files[review.Base], c.files[review.Head]
	groups, bodies, incomplete := duplicateMethods(a.language, before, after, c.powers, &budget)
	reportDuplicateGroups(ctx, DuplicateMethods, rule, groups, c.lineage, a.results)
	if incomplete {
		c.limits[DuplicateMethods] = "duplicate_method_shape_unverified"
	}
	if budget.left < 0 {
		c.limits[DuplicateMethods] = duplicateLimit
	}
	return bodies
}

func (c duplicateComparison) reportBlocks(ctx context.Context, methods map[*duplicateFile][]duplicateOccurrence) {
	a := c.analysis
	rule := a.policy.Rule(a.language, DuplicateCodeBlocks)
	if !rule.Enabled || ctx.Err() != nil {
		return
	}
	budget := duplicateBudget{ctx: ctx, left: maxDuplicateComparisons}
	groups, limited := duplicateBlocks(c.files, c.powers, methods, rule.Threshold, &budget)
	reportDuplicateGroups(ctx, DuplicateCodeBlocks, rule, groups, c.lineage, a.results)
	if limited || c.lineage.budget.left < 0 {
		c.limits[DuplicateCodeBlocks] = duplicateLimit
	}
}

func (c duplicateComparison) reportStrings(
	ctx context.Context, indexed duplicateSourceIndex, changedBase map[string]bool,
) {
	a := c.analysis
	rule := a.policy.Rule(a.language, DuplicateStringLiterals)
	if !rule.Enabled || ctx.Err() != nil {
		return
	}
	minimum := a.policy.MinDuplicateStringLength[a.language]
	before, after := indexed.literals[review.Base], indexed.literals[review.Head]
	lineage := c.lineage
	if indexed.literalFallback {
		lineage = pairDuplicateCallables(ctx, indexed.literals, changedBase, c.powers)
		lineage.budget.left = c.lineage.budget.left
	}
	groups := duplicateStrings(ctx, before, after, minimum)
	reportLiteralGroups(ctx, rule, groups, lineage, after, a.results)
	if indexed.literalLimit != "" {
		c.limits[DuplicateStringLiterals] = indexed.literalLimit
	}
	if lineage.budget.left < 0 {
		c.limits[DuplicateStringLiterals] = duplicateLimit
	}
}

func (c duplicateComparison) applyLimits() {
	a := c.analysis
	for path, result := range a.results {
		for _, id := range duplicateRuleIDs() {
			if !a.policy.Rule(a.language, id).Enabled {
				continue
			}
			result.limitRule(id, c.limits[id])
			for _, detail := range c.details[id] {
				result.limitRuleAt(id, detail)
			}
		}
		a.results[path] = result
	}
}
