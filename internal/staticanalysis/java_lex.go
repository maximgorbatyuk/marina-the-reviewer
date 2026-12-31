package staticanalysis

import (
	"bytes"
	"context"
	"sort"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type javaLexicalInput struct {
	data    []byte
	escapes []javaEscapeEnd
}

type javaEscapeEnd struct {
	translated, original int
}

func (input javaLexicalInput) originalSpan(span branchSpan) branchSpan {
	if !span.valid() {
		return branchSpan{}
	}
	return branchSpan{input.originalOffset(span.start), input.originalOffset(span.end)}
}

func (input javaLexicalInput) originalOffset(offset int) int {
	i := sort.Search(len(input.escapes), func(i int) bool { return input.escapes[i].translated > offset })
	if i == 0 {
		return offset
	}
	last := input.escapes[i-1]
	return offset + last.original - last.translated
}

func translateJavaSource(ctx context.Context, source string) (javaLexicalInput, bool) {
	var input javaLexicalInput
	if !strings.Contains(source, `\u`) {
		input.data = []byte(source)
		input.normalizeBareReturns()
		return input, ctx.Err() == nil
	}
	input.data = make([]byte, 0, len(source))
	backslashes, lastCheck := 0, 0
	previousEscape := false
	for offset := 0; offset < len(source); {
		if offset-lastCheck >= 4096 {
			if ctx.Err() != nil {
				return javaLexicalInput{}, false
			}
			lastCheck = offset
		}
		current := source[offset]
		if current == '\\' && (previousEscape || backslashes%2 == 0) && strings.HasPrefix(source[offset:], `\u`) {
			value, end, ok := readJavaEscape(source, offset)
			if !ok || value == 0 {
				return javaLexicalInput{}, false
			}
			if utf16.IsSurrogate(value) {
				low, pairEnd, ok := readJavaEscape(source, end)
				if !ok {
					return javaLexicalInput{}, false
				}
				value = utf16.DecodeRune(value, low)
				if value == utf8.RuneError {
					return javaLexicalInput{}, false
				}
				end = pairEnd
			}
			input.data = utf8.AppendRune(input.data, value)
			input.escapes = append(input.escapes, javaEscapeEnd{translated: len(input.data), original: end})
			previousEscape = true
			offset = end
			if value == '\\' {
				backslashes++
			} else {
				backslashes = 0
			}
			continue
		}
		input.data = append(input.data, current)
		previousEscape = false
		offset++
		if current == '\\' {
			backslashes++
		} else {
			backslashes = 0
		}
	}
	input.normalizeBareReturns()
	return input, ctx.Err() == nil
}

func (input javaLexicalInput) normalizeBareReturns() {
	// The grammar stops line comments at LF, while Java also permits lone CR terminators.
	for start := 0; start < len(input.data); {
		index := bytes.IndexByte(input.data[start:], '\r')
		if index < 0 {
			return
		}
		at := start + index
		if at+1 == len(input.data) || input.data[at+1] != '\n' {
			input.data[at] = '\n'
		}
		start = at + 1
	}
}

func readJavaEscape(source string, start int) (rune, int, bool) {
	if !strings.HasPrefix(source[start:], `\u`) {
		return 0, start, false
	}
	end := start + 2
	for end < len(source) && source[end] == 'u' {
		end++
	}
	if end+4 > len(source) {
		return 0, start, false
	}
	var value rune
	for i := end; i < end+4; i++ {
		value <<= 4
		c := source[i]
		switch {
		case '0' <= c && c <= '9':
			value += rune(c - '0')
		case 'a' <= c && c <= 'f':
			value += rune(c-'a') + 10
		case 'A' <= c && c <= 'F':
			value += rune(c-'A') + 10
		default:
			return 0, start, false
		}
	}
	return value, end + 4, true
}
