package staticanalysis

import (
	"context"
	"sort"
	"strings"
	"unicode/utf8"
)

func newDuplicatePositionFile(ctx context.Context, source analyzedSource) *duplicateFile {
	file := &duplicateFile{lines: []int{0}}
	content := source.metrics.duplicateContent
	for offset := 0; offset < len(content); {
		next := strings.IndexByte(content[offset:], '\n')
		if next < 0 {
			break
		}
		offset += next + 1
		file.lines = append(file.lines, offset)
	}
	file.indexDuplicateRevision(ctx, source)
	return file
}

func newDuplicateFile(ctx context.Context, source analyzedSource) *duplicateFile {
	file := newDuplicatePositionFile(ctx, source)
	tokens := source.metrics.duplicateTokens
	file.tokenLines = make([]duplicateTokenLines, 0, len(tokens))
	file.prefix = make([]uint64, 1, len(tokens)+1)
	line, nextSignificant, previousEnd := 0, 0, 0
	for _, raw := range tokens {
		if ctx.Err() != nil || !validDuplicateToken(raw, previousEnd, len(source.metrics.duplicateContent)) {
			return nil
		}
		token := file.normalizeToken(raw, line)
		nextSignificant = file.addNormalizedToken(token, nextSignificant)
		line, previousEnd = token.lastLine-1, token.end
	}
	return file
}

func validDuplicateToken(token metricToken, previousEnd, contentLength int) bool {
	return token.start >= previousEnd && token.end > token.start && token.end <= contentLength
}

func (file *duplicateFile) normalizeToken(raw metricToken, line int) duplicateToken {
	for line+1 < len(file.lines) && file.lines[line+1] <= raw.start {
		line++
	}
	finalLine := line
	for finalLine+1 < len(file.lines) && file.lines[finalLine+1] <= raw.end-1 {
		finalLine++
	}
	token := file.rawTokenLexeme(raw)
	token.line, token.lastLine = line+1, finalLine+1
	return token
}

func (file *duplicateFile) addNormalizedToken(token duplicateToken, nextSignificant int) int {
	file.tokenLines = append(file.tokenLines, duplicateTokenLines{uint32(token.line), uint32(token.lastLine)})
	if duplicateStatementEnd(token) {
		file.statementEnds = append(file.statementEnds, len(file.tokenLines))
	}
	if duplicateStatementEnd(token) || token.value == "{" {
		file.blockStarts = append(file.blockStarts, len(file.tokenLines))
	}
	hash := duplicateHash(token.value, token.endStatement)
	file.prefix = append(file.prefix, file.prefix[len(file.prefix)-1]*duplicateHashFactor+hash)
	content := file.source.metrics.duplicateContent
	for row := max(token.line-1, nextSignificant); row < token.lastLine; row++ {
		start, end := max(token.start, file.lines[row]), token.end
		if row+1 < len(file.lines) {
			end = min(end, file.lines[row+1])
		}
		if strings.TrimSpace(content[start:end]) != "" {
			file.significant = append(file.significant, row+1)
			nextSignificant = row + 1
		}
	}
	return nextSignificant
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

func (file *duplicateFile) tokenCount() int {
	if file.literalOnly {
		return 0
	}
	return len(file.source.metrics.duplicateTokens)
}

func (file *duplicateFile) tokenSpan(span branchSpan) (start, end int) {
	tokens := file.source.metrics.duplicateTokens
	start = sort.Search(file.tokenCount(), func(i int) bool { return tokens[i].start >= span.start })
	end = sort.Search(file.tokenCount(), func(i int) bool { return tokens[i].end > span.end })
	return start, end
}

func (file *duplicateFile) lineAt(offset int) int {
	return sort.Search(len(file.lines), func(i int) bool { return file.lines[i] > offset }) - 1
}

func (file *duplicateFile) position(span branchSpan) Range {
	content := file.source.metrics.duplicateContent
	start, end := file.lineAt(span.start), file.lineAt(span.end)
	return Range{StartLine: start + 1, StartColumn: 1 + utf8.RuneCountInString(content[file.lines[start]:span.start]),
		EndLine: end + 1, EndColumn: 1 + utf8.RuneCountInString(content[file.lines[end]:span.end])}
}

func (file *duplicateFile) tokenLexeme(i int) duplicateToken {
	token := file.rawTokenLexeme(file.source.metrics.duplicateTokens[i])
	if file.tokenLines != nil {
		lines := file.tokenLines[i]
		token.line, token.lastLine = int(lines.first), int(lines.last)
	}
	return token
}

func (file *duplicateFile) rawTokenLexeme(token metricToken) duplicateToken {
	metrics := file.source.metrics
	value := token.spelling
	if value == "" {
		value = metrics.duplicateContent[token.start:token.end]
	}
	return duplicateToken{metricToken: token, value: value, endStatement: metrics.duplicateBoundaries[token.start]}
}

func (file *duplicateFile) literalToken(i int) duplicateToken {
	token := file.tokenLexeme(i)
	if token.line == 0 {
		token.line = file.lineAt(token.start) + 1
		token.lastLine = file.lineAt(token.end-1) + 1
	}
	return token
}
