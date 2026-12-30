package staticanalysis

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sort"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type styleCandidate struct {
	id           RuleID
	span         branchSpan
	key, message string
	position     Range
	scope        Range
}

type styleKey struct {
	id    RuleID
	value string
	scope Range
}

type styleFileCandidates struct {
	candidates []styleCandidate
	reasons    map[RuleID]string
}

type styleMatchKey struct {
	styleKey
	line, column int
}

type styleMatcher struct {
	used       []bool
	byPosition map[styleMatchKey][]int
	byKey      map[styleKey][]int
}

type styleBaseCandidates struct {
	styleFileCandidates
	matcher styleMatcher
}

type stylePrior struct {
	base      *styleBaseCandidates
	scope     Range
	uncertain bool
}

func compareStyle(ctx context.Context, policy Policy, language Language, before, after []analyzedSource, matches []functionMatch, parse func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error), results map[string]structuralFileResult) error {
	base := make(map[string]analyzedSource, len(before))
	for _, file := range before {
		base[file.path] = file
	}
	functions := map[string]map[Range]*functionMatch{}
	for i := range matches {
		match := &matches[i]
		if functions[match.file] == nil {
			functions[match.file] = map[Range]*functionMatch{}
		}
		functions[match.file][match.function.position] = match
	}
	oldFiles := map[string]*styleBaseCandidates{}
	lookup := func(path string) (*styleBaseCandidates, error) {
		if old, exists := oldFiles[path]; exists {
			return old, nil
		}
		source, exists := base[path]
		if !exists || !source.metrics.complete {
			return nil, nil
		}
		probes := styleProbeCache{parsed: map[string]bool{}, left: maxCommentProbes}
		old, err := collectStyleCandidates(ctx, policy, language, source, parse, &probes)
		if err != nil {
			return nil, err
		}
		indexed := &styleBaseCandidates{old, newStyleMatcher(old.candidates)}
		oldFiles[path] = indexed
		return indexed, nil
	}
	for _, current := range after {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !current.report {
			continue
		}
		prior, err := lookup(current.predecessor)
		if err != nil {
			return err
		}
		probes := styleProbeCache{parsed: map[string]bool{}, left: maxCommentProbes}
		head, err := collectStyleCandidates(ctx, policy, language, current, parse, &probes)
		if err != nil {
			return err
		}
		result := results[current.path]
		for _, id := range styleRuleIDs() {
			result.limitRule(id, head.reasons[id])
			if prior != nil {
				result.limitRule(id, prior.reasons[id])
			}
		}
		projected := symbolLineMap(ctx, current.hunks, false)
		scopes := functions[current.path]
		scopePriors := make(map[Range]stylePrior, min(len(scopes), len(head.candidates))+1)
		scopePriors[Range{}] = stylePrior{base: prior}
		detected := make([]bool, len(head.candidates))
		for i, candidate := range head.candidates {
			owner, exists := scopePriors[candidate.scope]
			if !exists {
				match := scopes[candidate.scope]
				owner.uncertain = match == nil || match.ambiguous
				if !owner.uncertain && match.before != nil {
					owner.base, err = lookup(match.beforePath)
					if err != nil {
						return err
					}
					owner.scope = match.before.position
				}
				scopePriors[candidate.scope] = owner
			}
			if owner.base == nil || owner.base != prior {
				continue
			}
			key := styleKey{candidate.id, candidate.key, owner.scope}
			line := projectSymbolLine(projected, candidate.position.StartLine)
			detected[i] = owner.base.matcher.consumePosition(styleMatchKey{key, line, candidate.position.StartColumn})
		}
		for i, candidate := range head.candidates {
			if detected[i] {
				continue
			}
			owner := scopePriors[candidate.scope]
			if owner.uncertain {
				result.limitRule(candidate.id, "style_comparison_unproved")
				continue
			}
			if owner.base != nil {
				if reason := owner.base.reasons[candidate.id]; reason != "" {
					result.limitRule(candidate.id, reason)
					continue
				}
				if owner.base.matcher.consumeKey(styleKey{candidate.id, candidate.key, owner.scope}) {
					continue
				}
			}
			result.findings = append(result.findings, Finding{RuleID: candidate.id, Severity: policy.Rule(language, candidate.id).Severity,
				Range: candidate.position, Message: candidate.message})
		}
		results[current.path] = result
	}
	return ctx.Err()
}

func newStyleMatcher(candidates []styleCandidate) styleMatcher {
	matcher := styleMatcher{used: make([]bool, len(candidates)), byPosition: map[styleMatchKey][]int{}, byKey: map[styleKey][]int{}}
	for i, candidate := range candidates {
		key := styleKey{candidate.id, candidate.key, candidate.scope}
		position := styleMatchKey{key, candidate.position.StartLine, candidate.position.StartColumn}
		matcher.byPosition[position] = append(matcher.byPosition[position], i)
		matcher.byKey[key] = append(matcher.byKey[key], i)
	}
	return matcher
}

func (matcher *styleMatcher) consumePosition(key styleMatchKey) bool {
	indexes, found := matcher.consume(matcher.byPosition[key])
	if len(indexes) == 0 {
		delete(matcher.byPosition, key)
	} else {
		matcher.byPosition[key] = indexes
	}
	return found
}

func (matcher *styleMatcher) consumeKey(key styleKey) bool {
	indexes, found := matcher.consume(matcher.byKey[key])
	if len(indexes) == 0 {
		delete(matcher.byKey, key)
	} else {
		matcher.byKey[key] = indexes
	}
	return found
}

func (matcher *styleMatcher) consume(indexes []int) ([]int, bool) {
	for i, index := range indexes {
		if !matcher.used[index] {
			matcher.used[index] = true
			return indexes[i+1:], true
		}
	}
	return nil, false
}

func assignStyleScopes(candidates []styleCandidate, functions []functionMetrics) {
	if len(candidates) == 0 || len(functions) == 0 {
		return
	}
	scopes := make([]Range, 0, len(functions))
	for _, function := range functions {
		if !function.duplicateSynthetic && function.position.StartLine != 0 {
			scopes = append(scopes, function.position)
		}
	}
	slices.SortStableFunc(scopes, func(a, b Range) int {
		return cmp.Or(compareStylePosition(a.StartLine, a.StartColumn, b.StartLine, b.StartColumn),
			compareStylePosition(b.EndLine, b.EndColumn, a.EndLine, a.EndColumn))
	})
	var active []Range
	for i := range candidates {
		candidate := &candidates[i]
		position := candidate.position
		for len(scopes) != 0 && compareStylePosition(scopes[0].StartLine, scopes[0].StartColumn, position.StartLine, position.StartColumn) <= 0 {
			scope := scopes[0]
			scopes = scopes[1:]
			for len(active) != 0 && compareStylePosition(active[len(active)-1].EndLine, active[len(active)-1].EndColumn, scope.StartLine, scope.StartColumn) <= 0 {
				active = active[:len(active)-1]
			}
			active = append(active, scope)
		}
		for len(active) != 0 && compareStylePosition(active[len(active)-1].EndLine, active[len(active)-1].EndColumn, position.StartLine, position.StartColumn) <= 0 {
			active = active[:len(active)-1]
		}
		for i := len(active) - 1; i >= 0; i-- {
			scope := active[i]
			if compareStylePosition(scope.EndLine, scope.EndColumn, position.EndLine, position.EndColumn) >= 0 {
				candidate.scope = scope
				break
			}
		}
	}
}

func compareStylePosition(line, column, otherLine, otherColumn int) int {
	return cmp.Or(cmp.Compare(line, otherLine), cmp.Compare(column, otherColumn))
}

func collectStyleCandidates(ctx context.Context, policy Policy, language Language, source analyzedSource, parse func(context.Context, *review.SourceSnapshot, string) (sourceMetrics, error), probes *styleProbeCache) (styleFileCandidates, error) {
	evidence := source.metrics.style
	result := styleFileCandidates{reasons: maps.Clone(evidence.reasons)}
	if result.reasons == nil {
		result.reasons = map[RuleID]string{}
	}
	content := source.metrics.duplicateContent
	candidates, reasons, err := commentStyleCandidates(ctx, policy, language, source, parse, probes)
	if err != nil {
		return styleFileCandidates{}, err
	}
	maps.Copy(result.reasons, reasons)
	if policy.Rule(language, NamingConvention).Enabled {
		for _, name := range evidence.names {
			if form := expectedStyleName(language, name); form != "" {
				candidates = append(candidates, styleCandidate{id: NamingConvention, span: name.span, key: name.name + ":" + form,
					message: "Use " + form + " for this declaration name."})
			}
		}
	}
	if policy.Rule(language, MagicNumber).Enabled && !styleTestPath(source.path) {
		allowed := styleAllowedNumbers(policy, language)
		for _, number := range evidence.numbers {
			value, ok := styleNumberValue(number.value)
			if !ok {
				result.reasons[MagicNumber] = "numeric_literal_unverified"
				continue
			}
			if !slices.Contains(allowed, value) {
				candidates = append(candidates, styleCandidate{id: MagicNumber, span: number.span, key: value,
					message: "Give this numeric literal a named constant."})
			}
		}
	}
	result.candidates = slices.DeleteFunc(candidates, func(c styleCandidate) bool { return !c.span.valid() || c.span.end > len(content) })
	slices.SortStableFunc(result.candidates, func(a, b styleCandidate) int { return cmp.Compare(a.span.start, b.span.start) })
	points := make([]metricPositionPoint, 0, 2*len(result.candidates))
	for i := range result.candidates {
		candidate := &result.candidates[i]
		points = append(points, metricPositionPoint{candidate.span.start, &candidate.position.StartLine, &candidate.position.StartColumn},
			metricPositionPoint{candidate.span.end, &candidate.position.EndLine, &candidate.position.EndColumn})
	}
	if err := assignMetricPositions(ctx, content, points); err != nil {
		return styleFileCandidates{}, err
	}
	assignStyleScopes(result.candidates, source.metrics.functions)
	return result, ctx.Err()
}

func styleAllowedNumbers(policy Policy, language Language) []string {
	if values, exists := policy.AllowedMagicNumbers[language]; exists {
		return values
	}
	return defaultMagicNumbers
}

func styleBodyRanges(functions []functionMetrics) []branchSpan {
	var ranges []branchSpan
	for _, function := range functions {
		if function.duplicateBody.valid() {
			ranges = append(ranges, function.duplicateBody)
		}
	}
	slices.SortFunc(ranges, func(a, b branchSpan) int { return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end)) })
	outer := ranges[:0]
	for _, span := range ranges {
		if len(outer) == 0 || outer[len(outer)-1].end <= span.start {
			outer = append(outer, span)
		}
	}
	return outer
}

func styleInBody(ranges []branchSpan, span branchSpan) bool {
	i := sort.Search(len(ranges), func(i int) bool { return ranges[i].end >= span.end })
	return i < len(ranges) && ranges[i].start <= span.start
}
