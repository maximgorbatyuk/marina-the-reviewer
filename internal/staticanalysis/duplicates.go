package staticanalysis

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	maxDuplicateLiteralsPerFile = 4096
	maxDuplicateTokensPerFile   = 65536
	maxDuplicateIndexBytes      = 64 << 20
	maxDuplicateComparisons     = 1 << 21
	duplicateHashFactor         = 1099511628211
	duplicateLimit              = "duplicate_comparison_limit"
)

type duplicateLiteral struct {
	span  branchSpan
	value string
	java  javaLiteralEvidence
}

type duplicateToken struct {
	metricToken
	value          string
	endStatement   bool
	line, lastLine int
}

type duplicateFile struct {
	source        analyzedSource
	lines         []int
	tokenLines    []duplicateTokenLines
	significant   []int
	statementEnds []int
	blockStarts   []int
	prefix        []uint64
	project       []symbolLineBand
	callables     []duplicateCallable
	literalOnly   bool
}

type duplicateTokenLines struct {
	first, last uint32
}

type duplicateOccurrence struct {
	file        *duplicateFile
	start, end  int
	position    Range
	literal     *duplicateLiteral
	function    *functionMetrics
	methodGroup *duplicateGroup
	binding     string
	lines       int
}

type duplicateKey struct {
	hash   uint64
	tokens int
	text   string
}

type duplicateGroup struct {
	before, after []duplicateOccurrence
}

type duplicateBudget struct {
	ctx  context.Context
	left int
}

func (b *duplicateBudget) take() bool {
	b.left--
	return b.left >= 0 && b.ctx.Err() == nil
}

func duplicatesEnabled(policy Policy, language Language) bool {
	return slices.ContainsFunc(duplicateRuleIDs(), func(id RuleID) bool { return policy.Rule(language, id).Enabled })
}

func firstDuplicateReason(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func duplicateTokensEqual(a, b duplicateToken) bool {
	return a.endStatement == b.endStatement && a.value == b.value
}

func duplicateEqual(a, b duplicateOccurrence, budget *duplicateBudget) bool {
	if a.end-a.start != b.end-b.start {
		return false
	}
	for i := range a.end - a.start {
		if !budget.take() || !duplicateTokensEqual(a.file.tokenLexeme(a.start+i), b.file.tokenLexeme(b.start+i)) {
			return false
		}
	}
	return true
}

func duplicateMethods(language Language, before, after []*duplicateFile, powers []uint64, budget *duplicateBudget) ([]*duplicateGroup, map[*duplicateFile][]duplicateOccurrence, bool) {
	index := map[duplicateKey][]*duplicateGroup{}
	var groups []*duplicateGroup
	bodies := map[*duplicateFile][]duplicateOccurrence{}
	incomplete := false
	for side, files := range [2][]*duplicateFile{before, after} {
		for _, file := range files {
			functions := file.source.metrics.functions
			for i := range functions {
				if !budget.take() {
					return groups, bodies, incomplete
				}
				function := &functions[i]
				span := function.duplicateBody
				if !span.valid() || function.closure || function.duplicateSynthetic {
					continue
				}
				if (language == JavaScript || language == TypeScript) && function.duplicateShape == "" {
					incomplete = true
					continue
				}
				start, end := file.tokenSpan(span)
				if !file.duplicateNonempty(start, end, budget) {
					continue
				}
				occurrence := duplicateOccurrence{file: file, start: start, end: end, position: function.position, function: function}
				key := file.key(start, end, powers)
				key.text = function.duplicateShape
				group := duplicateTokenGroup(index[key], occurrence, budget)
				if group == nil {
					group = &duplicateGroup{}
					index[key] = append(index[key], group)
					groups = append(groups, group)
				}
				if side == 0 {
					group.before = append(group.before, occurrence)
				} else {
					occurrence.methodGroup = group
					group.after = append(group.after, occurrence)
					bodies[file] = append(bodies[file], occurrence)
				}
			}
		}
	}
	return groups, bodies, incomplete
}

func (file *duplicateFile) duplicateNonempty(start, end int, budget *duplicateBudget) bool {
	for i := start; i < end; i++ {
		if !budget.take() {
			return false
		}
		token := file.tokenLexeme(i)
		if token.value != "{" && token.value != "}" && token.value != ";" {
			return true
		}
	}
	return false
}

func duplicateTokenGroup(groups []*duplicateGroup, occurrence duplicateOccurrence, budget *duplicateBudget) *duplicateGroup {
	for _, group := range groups {
		if budget.left < 0 {
			return nil
		}
		example := group.after
		if len(example) == 0 {
			example = group.before
		}
		if len(example) != 0 && duplicateEqual(example[0], occurrence, budget) {
			return group
		}
	}
	return nil
}

func duplicateStrings(ctx context.Context, before, after []*duplicateFile, minLength int) []*duplicateGroup {
	index := map[string]*duplicateGroup{}
	var groups []*duplicateGroup
	for side, files := range [2][]*duplicateFile{before, after} {
		for _, file := range files {
			content := file.source.metrics.duplicateContent
			for i := range file.source.metrics.duplicateLiterals {
				literal := &file.source.metrics.duplicateLiterals[i]
				if ctx.Err() != nil {
					return groups
				}
				if literal.value == "" || !literal.span.valid() || literal.span.end > len(content) ||
					minLength > 0 && duplicateStringLength(file.source.language, literal.value) < minLength {
					continue
				}
				start, end := file.tokenSpan(literal.span)
				group := index[literal.value]
				if group == nil {
					group = &duplicateGroup{}
					index[literal.value] = group
					groups = append(groups, group)
				}
				occurrence := duplicateOccurrence{file: file, start: start, end: end, position: file.position(literal.span), literal: literal}
				if start < end {
					if occurrence.callable() == nil {
						occurrence.binding = file.literalStatementBinding(start)
					} else {
						occurrence.binding = file.literalBinding(start, end)
					}
				}
				if side == 0 {
					group.before = append(group.before, occurrence)
				} else {
					group.after = append(group.after, occurrence)
				}
			}
		}
	}
	return groups
}

func duplicateStringLength(language Language, value string) int {
	if language == JavaScript || language == TypeScript {
		return webDuplicateStringLength(value)
	}
	return utf8.RuneCountInString(value)
}

func (file *duplicateFile) literalStatementBinding(start int) string {
	const maxStatementTokens, maxStatementBytes = 32, 1024
	first, size := start, 0
	for first > 0 {
		previous := file.tokenLexeme(first - 1)
		if previous.endStatement || previous.value == ";" || previous.value == "{" || previous.value == "}" {
			break
		}
		size += len(previous.value)
		if start-first == maxStatementTokens || size > maxStatementBytes {
			return ""
		}
		first--
	}
	var binding strings.Builder
	// Include the declarator so a different declaration cannot consume an old occurrence.
	for i := first; i < start; i++ {
		token := file.tokenLexeme(i)
		fmt.Fprintf(&binding, "%d:%s", len(token.value), token.value)
	}
	return binding.String()
}

func (file *duplicateFile) literalBinding(start, end int) string {
	// Nearby same-line tokens distinguish a replaced occurrence from one on an unchanged row.
	var binding strings.Builder
	if start < end {
		first, last := file.literalToken(start), file.literalToken(end-1)
		for i := max(0, start-3); i < start; i++ {
			token := file.literalToken(i)
			if token.line == first.line {
				fmt.Fprintf(&binding, "%d:%s", len(token.value), token.value)
			}
		}
		binding.WriteByte(0)
		for i := end; i < min(end+2, file.tokenCount()); i++ {
			token := file.literalToken(i)
			if token.line == last.lastLine {
				fmt.Fprintf(&binding, "%d:%s", len(token.value), token.value)
			}
		}
	}
	return binding.String()
}

type duplicateIdentity struct {
	scope         *duplicateCallable
	path, binding string
	line, column  int
}

type duplicateMatch struct {
	index, count int
}

func duplicateSurvivors(ctx context.Context, id RuleID, group *duplicateGroup, lineage *duplicateLineage) []bool {
	survived, _ := duplicateMatchedOccurrences(ctx, id, group, lineage)
	return survived
}

func duplicateMatchedOccurrences(ctx context.Context, id RuleID, group *duplicateGroup, lineage *duplicateLineage) (survived, used []bool) {
	used = make([]bool, len(group.before))
	survived = make([]bool, len(group.after))
	for pass := range 3 {
		base, head := map[duplicateIdentity]duplicateMatch{}, map[duplicateIdentity]duplicateMatch{}
		for i, occurrence := range group.before {
			if !used[i] && ctx.Err() == nil {
				indexDuplicateIdentity(base, lineage.identity(occurrence, id, pass, false), i)
			}
		}
		for i, occurrence := range group.after {
			if !survived[i] && ctx.Err() == nil {
				indexDuplicateIdentity(head, lineage.identity(occurrence, id, pass, true), i)
			}
		}
		for key, next := range head {
			prior := base[key]
			if next.count == 1 && prior.count == 1 {
				survived[next.index], used[prior.index] = true, true
			}
		}
	}
	return survived, used
}

func indexDuplicateIdentity(index map[duplicateIdentity]duplicateMatch, key duplicateIdentity, i int) {
	if key != (duplicateIdentity{}) {
		match := index[key]
		match.index, match.count = i, match.count+1
		index[key] = match
	}
}

func reportDuplicateGroups(ctx context.Context, id RuleID, rule RuleSettings, groups []*duplicateGroup, lineage *duplicateLineage, results map[string]structuralFileResult) {
	for _, group := range groups {
		if ctx.Err() != nil {
			return
		}
		minimum := 2
		if id == DuplicateStringLiterals {
			minimum = rule.Threshold
		}
		if len(group.after) < minimum {
			continue
		}
		survived := duplicateSurvivors(ctx, id, group, lineage)
		first := 0
		for i, occurrence := range group.after {
			if survived[i] || !occurrence.file.source.report {
				first = i
				break
			}
		}
		companion := group.after[first]
		for i, occurrence := range group.after {
			if ctx.Err() != nil {
				return
			}
			if i == first || !occurrence.file.source.report || survived[i] {
				continue
			}
			path := occurrence.file.source.path
			result := results[path]
			if lineage.unverifiable(occurrence) {
				result.limitRuleAt(id, occurrence.comparisonLimitation())
				results[path] = result
				continue
			}
			finding := duplicateFinding(id, rule, group, occurrence, lineage.opaqueBase)
			finding.Related = []RelatedLocation{{Path: companion.file.source.path, Range: companion.position}}
			classifyDuplicatePublication(ctx, &finding, group, occurrence)
			result.findings = append(result.findings, finding)
			results[path] = result
		}
	}
}

func (o duplicateOccurrence) comparisonLimitation() RuleLimitation {
	detail := RuleLimitation{
		Reason: "duplicate_base_comparison_limited", Revision: "head",
		Path: o.file.source.path, Line: o.position.StartLine,
	}
	if owner := o.callable(); owner != nil {
		detail.Symbol = owner.function.name
	}
	return detail
}

func duplicateFinding(id RuleID, rule RuleSettings, group *duplicateGroup, occurrence duplicateOccurrence, opaqueBase bool) Finding {
	switch id {
	case DuplicateStringLiterals:
		var previous *int
		if old := len(group.before); old > 0 && !opaqueBase {
			previous = &old
		}
		finding := measuredFinding(id, rule, occurrence.position, fmt.Sprintf("String literal occurs %d times in the available sources.", len(group.after)), len(group.after), previous)
		finding.Threshold.Kind = LowerBound
		return finding
	case DuplicateCodeBlocks:
		finding := measuredFinding(id, rule, occurrence.position, fmt.Sprintf("This %d-line code block repeats another fragment.", occurrence.lines), occurrence.lines, nil)
		finding.Threshold.Kind = LowerBound
		return finding
	default:
		function := occurrence.function
		return Finding{RuleID: id, Severity: rule.Severity, Range: occurrence.position,
			DeclaringType: function.owner, Symbol: function.name, SymbolRange: &function.position, Message: "This method has the same body as another method."}
	}
}
