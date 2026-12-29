package staticanalysis

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	maxDuplicateLiteralsPerFile = 4096
	maxDuplicateTokensPerFile   = 65536
	maxDuplicateTokens          = 1 << 19
	maxDuplicateComparisons     = 1 << 21
	duplicateHashFactor         = 1099511628211
	duplicateLimit              = "duplicate_comparison_limit"
)

type duplicateLiteral struct {
	span  branchSpan
	value string
}

type duplicateToken struct {
	metricToken
	value          string
	endStatement   bool
	line, lastLine int
}

type duplicateFile struct {
	source      analyzedSource
	tokens      []duplicateToken
	lines       []int
	significant []int
	prefix      []uint64
	project     []symbolLineBand
	callables   []duplicateCallable
	owners      []int
}

type duplicateOccurrence struct {
	file        *duplicateFile
	start, end  int
	position    Range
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

func compareDuplicates(ctx context.Context, language Language, policy Policy, base, head []analyzedSource, gaps [2][]string, changedBase map[string]bool, results map[string]structuralFileResult) {
	before, baseLimited, baseLiteral := duplicateFiles(ctx, language, base)
	after, headLimited, headLiteral := duplicateFiles(ctx, language, head)
	limits := map[RuleID]string{}
	for _, id := range duplicateRuleIDs() {
		if len(gaps[0])+len(gaps[1]) != 0 || baseLimited || headLimited {
			limits[id] = "duplicate_context_incomplete"
		}
	}
	powers := duplicatePowers()
	budget := duplicateBudget{ctx: ctx, left: maxDuplicateComparisons}
	lineage := pairDuplicateCallables(ctx, before, after, changedBase, powers)
	methods := policy.Rule(language, DuplicateMethods)
	var methodBodies map[*duplicateFile][]duplicateOccurrence
	if methods.Enabled {
		groups, bodies, incomplete := duplicateMethods(language, before, after, powers, &budget)
		methodBodies = bodies
		reportDuplicateGroups(ctx, DuplicateMethods, methods, groups, lineage, results)
		if incomplete {
			limits[DuplicateMethods] = "duplicate_method_shape_unverified"
		}
		if budget.left < 0 {
			limits[DuplicateMethods] = duplicateLimit
		}
	}
	blocks := policy.Rule(language, DuplicateCodeBlocks)
	if blocks.Enabled && ctx.Err() == nil {
		budget.left = maxDuplicateComparisons
		groups, limited := duplicateBlocks(before, after, powers, methodBodies, blocks.Threshold, &budget)
		reportDuplicateGroups(ctx, DuplicateCodeBlocks, blocks, groups, lineage, results)
		if limited {
			limits[DuplicateCodeBlocks] = duplicateLimit
		}
	}
	literals := policy.Rule(language, DuplicateStringLiterals)
	if literals.Enabled && ctx.Err() == nil {
		groups := duplicateStrings(ctx, before, after)
		reportDuplicateGroups(ctx, DuplicateStringLiterals, literals, groups, lineage, results)
		if reason := firstDuplicateReason(baseLiteral, headLiteral); reason != "" {
			limits[DuplicateStringLiterals] = reason
		}
	}
	for path, result := range results {
		for _, id := range duplicateRuleIDs() {
			if policy.Rule(language, id).Enabled {
				if id != DuplicateMethods && lineage.budget.left < 0 {
					limits[id] = duplicateLimit
				}
				result.limitRule(id, limits[id])
			}
		}
		results[path] = result
	}
}

func firstDuplicateReason(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func duplicateFiles(ctx context.Context, language Language, sources []analyzedSource) ([]*duplicateFile, bool, string) {
	var files []*duplicateFile
	remaining, incomplete, literalReason := maxDuplicateTokens, false, ""
	for _, source := range sources {
		if ctx.Err() != nil {
			break
		}
		if source.language != language {
			continue
		}
		metrics := source.metrics
		if !metrics.complete || metrics.duplicateTokenLimited || len(metrics.duplicateTokens) > remaining {
			incomplete = true
			continue
		}
		file := newDuplicateFile(ctx, source)
		if file == nil {
			incomplete = true
			continue
		}
		file.indexDuplicateCallables(ctx)
		literalReason = firstDuplicateReason(literalReason, metrics.duplicateLiteralReason)
		files = append(files, file)
		remaining -= len(file.tokens)
	}
	return files, incomplete, literalReason
}

func newDuplicateFile(ctx context.Context, source analyzedSource) *duplicateFile {
	metrics := source.metrics
	file := &duplicateFile{
		source: source, lines: []int{0}, tokens: make([]duplicateToken, 0, len(metrics.duplicateTokens)),
		prefix: make([]uint64, 1, len(metrics.duplicateTokens)+1),
	}
	content := metrics.duplicateContent
	for offset := 0; offset < len(content); {
		next := strings.IndexByte(content[offset:], '\n')
		if next < 0 {
			break
		}
		offset += next + 1
		file.lines = append(file.lines, offset)
	}
	line, previousLine, previousEnd := 0, 0, 0
	for _, token := range metrics.duplicateTokens {
		if ctx.Err() != nil || token.start < previousEnd || token.end <= token.start || token.end > len(content) {
			return nil
		}
		for line+1 < len(file.lines) && file.lines[line+1] <= token.start {
			line++
		}
		value := token.spelling
		if value == "" {
			value = content[token.start:token.end]
		}
		finalLine := line
		for finalLine+1 < len(file.lines) && file.lines[finalLine+1] <= token.end-1 {
			finalLine++
		}
		for row := max(line, previousLine); row <= finalLine; row++ {
			start, end := max(token.start, file.lines[row]), token.end
			if row+1 < len(file.lines) {
				end = min(end, file.lines[row+1])
			}
			if strings.TrimSpace(content[start:end]) != "" {
				file.significant = append(file.significant, row+1)
				previousLine = row + 1
			}
		}
		endStatement := metrics.duplicateBoundaries[token.start]
		file.tokens = append(file.tokens, duplicateToken{token, value, endStatement, line + 1, finalLine + 1})
		hash := duplicateHash(value, endStatement)
		file.prefix = append(file.prefix, file.prefix[len(file.prefix)-1]*duplicateHashFactor+hash)
		line, previousEnd = finalLine, token.end
	}
	if source.predecessor != "" {
		file.project = symbolLineMap(ctx, source.hunks, false)
	}
	return file
}

func duplicateHash(value string, boundary bool) uint64 {
	hash := uint64(14695981039346656037)
	for i := range len(value) {
		hash = (hash ^ uint64(value[i])) * duplicateHashFactor
	}
	if boundary {
		hash *= duplicateHashFactor
	}
	return hash
}

func duplicatePowers() []uint64 {
	powers := make([]uint64, maxDuplicateTokensPerFile+1)
	powers[0] = 1
	for i := 1; i < len(powers); i++ {
		powers[i] = powers[i-1] * duplicateHashFactor
	}
	return powers
}

func (file *duplicateFile) key(start, end int, powers []uint64) duplicateKey {
	return duplicateKey{hash: file.prefix[end] - file.prefix[start]*powers[end-start], tokens: end - start}
}

func (file *duplicateFile) tokenSpan(span branchSpan) (start, end int) {
	start = sort.Search(len(file.tokens), func(i int) bool { return file.tokens[i].start >= span.start })
	end = sort.Search(len(file.tokens), func(i int) bool { return file.tokens[i].end > span.end })
	return start, end
}

func (file *duplicateFile) position(span branchSpan) Range {
	content := file.source.metrics.duplicateContent
	start := sort.Search(len(file.lines), func(i int) bool { return file.lines[i] > span.start }) - 1
	end := sort.Search(len(file.lines), func(i int) bool { return file.lines[i] > span.end }) - 1
	return Range{StartLine: start + 1, StartColumn: 1 + utf8.RuneCountInString(content[file.lines[start]:span.start]),
		EndLine: end + 1, EndColumn: 1 + utf8.RuneCountInString(content[file.lines[end]:span.end])}
}

func duplicateTokensEqual(a, b duplicateToken) bool {
	return a.endStatement == b.endStatement && a.value == b.value
}

func duplicateEqual(a, b duplicateOccurrence, budget *duplicateBudget) bool {
	if a.end-a.start != b.end-b.start {
		return false
	}
	for i := range a.end - a.start {
		if !budget.take() || !duplicateTokensEqual(a.file.tokens[a.start+i], b.file.tokens[b.start+i]) {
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
				if !duplicateNonempty(file.tokens[start:end], budget) {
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

func duplicateNonempty(tokens []duplicateToken, budget *duplicateBudget) bool {
	for _, token := range tokens {
		if !budget.take() {
			return false
		}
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

func duplicateStrings(ctx context.Context, before, after []*duplicateFile) []*duplicateGroup {
	index := map[string]*duplicateGroup{}
	var groups []*duplicateGroup
	for side, files := range [2][]*duplicateFile{before, after} {
		for _, file := range files {
			content := file.source.metrics.duplicateContent
			for _, literal := range file.source.metrics.duplicateLiterals {
				if ctx.Err() != nil {
					return groups
				}
				if literal.value == "" || !literal.span.valid() || literal.span.end > len(content) {
					continue
				}
				start, end := file.tokenSpan(literal.span)
				group := index[literal.value]
				if group == nil {
					group = &duplicateGroup{}
					index[literal.value] = group
					groups = append(groups, group)
				}
				occurrence := duplicateOccurrence{file: file, start: start, end: end, position: file.position(literal.span)}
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

func (file *duplicateFile) literalStatementBinding(start int) string {
	const maxStatementTokens, maxStatementBytes = 32, 1024
	first, size := start, 0
	for first > 0 {
		previous := file.tokens[first-1]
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
	for _, token := range file.tokens[first:start] {
		fmt.Fprintf(&binding, "%d:%s", len(token.value), token.value)
	}
	return binding.String()
}

func (file *duplicateFile) literalBinding(start, end int) string {
	// Nearby same-line tokens distinguish a replaced occurrence from one on an unchanged row.
	var binding strings.Builder
	if start < end {
		for i := max(0, start-3); i < start; i++ {
			if file.tokens[i].line == file.tokens[start].line {
				fmt.Fprintf(&binding, "%d:%s", len(file.tokens[i].value), file.tokens[i].value)
			}
		}
		binding.WriteByte(0)
		for i := end; i < min(end+2, len(file.tokens)); i++ {
			if file.tokens[i].line == file.tokens[end-1].lastLine {
				fmt.Fprintf(&binding, "%d:%s", len(file.tokens[i].value), file.tokens[i].value)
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
	used := make([]bool, len(group.before))
	survived := make([]bool, len(group.after))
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
	return survived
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
				result.limitRule(id, "duplicate_base_comparison_limited")
				results[path] = result
				continue
			}
			finding := duplicateFinding(id, rule, group, occurrence, lineage.opaqueBase)
			finding.Related = []RelatedLocation{{Path: companion.file.source.path, Range: companion.position}}
			result.findings = append(result.findings, finding)
			results[path] = result
		}
	}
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
