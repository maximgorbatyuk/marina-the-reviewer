package staticanalysis

import (
	"context"
	"go/scanner"
	"go/token"
	"slices"
	"strconv"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func duplicateSources(
	ctx context.Context, files []review.FileSnapshot, a languageAnalysis, sources typeSources,
) typeSources {
	if a.language != Go {
		return sources
	}
	budget := duplicateBudget{ctx: ctx, left: maxDuplicateComparisons}
	probed := map[string]bool{}
	targets := map[string]*duplicateFile{}
	for _, file := range files {
		if !budget.take() {
			break
		}
		if !unchangedMalformedGo(file, a.base) {
			continue
		}
		lexical := lexGoDuplicateContext(file.Base.Content, &budget)
		if lexical == nil {
			continue
		}
		lexical.limitPossibleDuplicates(a, targets, &budget)
		probed[file.OldPath] = true
	}
	for revision, entries := range sources.files {
		if len(probed) != 0 {
			sources.files[revision] = slices.DeleteFunc(slices.Clone(entries), func(entry analyzedSource) bool {
				return !entry.metrics.complete && probed[entry.path]
			})
		}
	}
	return sources
}

func unchangedMalformedGo(file review.FileSnapshot, base map[string]sourceMetrics) bool {
	if file.Operation != "context" || file.OldPath != file.NewPath {
		return false
	}
	if fileLinkOrBinary(file, review.Base) || fileLinkOrBinary(file, review.Head) ||
		file.Base == nil || file.Head == nil {
		return false
	}
	prior, exists := base[file.OldPath]
	return exists && !prior.complete && len(file.Base.Content) <= maxGoEvidenceBytes &&
		file.Base.Content == file.Head.Content
}

type goDuplicateLexicon struct {
	file     *duplicateFile
	starts   map[string][]int
	literals map[string]bool
}

// The lexer can disprove a match, but duplicate findings still require parsed syntax.
func lexGoDuplicateContext(source string, budget *duplicateBudget) *goDuplicateLexicon {
	physical := token.NewFileSet().AddFile("", -1, len(source))
	var lexer scanner.Scanner
	lexer.Init(physical, []byte(source), func(token.Position, string) {}, 0)
	lexical := &goDuplicateLexicon{starts: map[string][]int{}, literals: map[string]bool{}}
	var tokens []metricToken
	for budget.take() {
		pos, kind, spelling := lexer.Scan()
		if lexer.ErrorCount != 0 || len(tokens) > maxDuplicateTokensPerFile {
			return nil
		}
		switch kind {
		case token.EOF:
			metrics := sourceMetrics{duplicateTokens: tokens, duplicateContent: source}
			lexical.file = newDuplicateFile(budget.ctx, analyzedSource{metrics: metrics})
			if lexical.file == nil {
				return nil
			}
			return lexical
		case token.SEMICOLON:
			continue
		}
		tok, valid := lexical.readToken(source, physical.Offset(pos), kind, spelling)
		if !valid {
			return nil
		}
		lexical.starts[tok.spelling] = append(lexical.starts[tok.spelling], len(tokens))
		tokens = append(tokens, tok)
	}
	return nil
}

func (lexical *goDuplicateLexicon) readToken(
	source string, offset int, kind token.Token, spelling string,
) (metricToken, bool) {
	if spelling == "" {
		spelling = kind.String()
	}
	end := offset + len(spelling)
	if kind == token.STRING {
		value, err := strconv.Unquote(spelling)
		if err != nil {
			return metricToken{}, false
		}
		lexical.literals[value] = true
		if spelling[0] == '`' {
			// The scanner strips carriage returns from raw strings.
			end = offset + strings.IndexByte(source[offset+1:], '`') + 2
		}
	}
	return metricToken{start: offset, end: end, spelling: spelling}, true
}

func (lexical *goDuplicateLexicon) limitPossibleDuplicates(
	a languageAnalysis, targets map[string]*duplicateFile, budget *duplicateBudget,
) {
	for _, target := range a.after {
		if !target.report {
			continue
		}
		result := a.results[target.path]
		for _, id := range duplicateRuleIDs() {
			settings := a.policy.Rule(Go, id)
			if settings.Enabled && lexical.possible(a.policy, id, target, targets, budget) {
				result.limitRule(id, "duplicate_context_incomplete")
			}
		}
		a.results[target.path] = result
	}
}

func (lexical *goDuplicateLexicon) possible(
	policy Policy, id RuleID, target analyzedSource, targets map[string]*duplicateFile, budget *duplicateBudget,
) bool {
	if !budget.take() {
		return true
	}
	if id == DuplicateStringLiterals {
		if target.metrics.duplicateLiteralReason != "" {
			return true
		}
		return slices.ContainsFunc(target.metrics.duplicateLiterals, func(literal duplicateLiteral) bool {
			return !budget.take() || lexical.literals[literal.value] && literal.value != "" &&
				duplicateStringLength(Go, literal.value) >= policy.MinDuplicateStringLength[Go]
		})
	}
	file, exists := targets[target.path]
	if !exists {
		budget.left -= len(target.metrics.duplicateTokens)
		if budget.left >= 0 && !target.metrics.duplicateTokenLimited {
			file = newDuplicateFile(budget.ctx, target)
		}
		targets[target.path] = file
	}
	if file == nil {
		return true
	}
	if id == DuplicateCodeBlocks {
		return lexical.possibleBlock(file, policy.Rule(Go, id).Threshold, budget)
	}
	return lexical.possibleMethod(file, budget)
}

func (lexical *goDuplicateLexicon) possibleMethod(file *duplicateFile, budget *duplicateBudget) bool {
	for _, method := range file.source.metrics.functions {
		if !budget.take() {
			return true
		}
		if method.closure || method.duplicateSynthetic || !method.duplicateBody.valid() {
			continue
		}
		first, last := file.tokenSpan(method.duplicateBody)
		if file.duplicateNonempty(first, last, budget) && lexical.anyMatch(file, first, last, 0, 0, budget) {
			return true
		}
	}
	return budget.left < 0
}

func (lexical *goDuplicateLexicon) possibleBlock(file *duplicateFile, minimum int, budget *duplicateBudget) bool {
	if minimum <= 0 {
		return true
	}
	for i := range file.tokenCount() {
		tok := file.tokenLexeme(i)
		if !budget.take() {
			return true
		}
		line, _ := slices.BinarySearch(file.significant, tok.line)
		if minimum > len(file.significant)-line {
			break
		}
		through := file.significant[line+minimum-1]
		if lexical.anyMatch(file, i, file.tokenCount(), through, minimum, budget) {
			return true
		}
	}
	return false
}

func (lexical *goDuplicateLexicon) anyMatch(
	target *duplicateFile, first, last, through, minimum int, budget *duplicateBudget,
) bool {
	for _, start := range lexical.starts[target.tokenLexeme(first).value] {
		if lexical.matchesTokens(start, target, first, last, through, minimum, budget) {
			return true
		}
	}
	return false
}

func (lexical *goDuplicateLexicon) matchesTokens(
	start int, target *duplicateFile, from, to, through, minimum int, budget *duplicateBudget,
) bool {
	prior := lexical.file
	first, _ := slices.BinarySearch(prior.significant, prior.tokenLexeme(start).line)
	for i := range min(prior.tokenCount()-start, to-from) {
		if !budget.take() {
			return true
		}
		a, b := prior.tokenLexeme(start+i), target.tokenLexeme(from+i)
		if a.value != b.value {
			return false
		}
		if minimum > 0 && b.lastLine >= through &&
			minimum <= len(prior.significant)-first &&
			a.lastLine >= prior.significant[first+minimum-1] {
			return true
		}
	}
	return minimum == 0 && prior.tokenCount()-start >= to-from
}
