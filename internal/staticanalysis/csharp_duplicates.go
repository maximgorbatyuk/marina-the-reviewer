package staticanalysis

import (
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/dobbo-ca/gositter"
)

func (m *csharpMetrics) collectDuplicateLiteral(node gositter.Node) {
	if m.duplicateLiteralReason == "duplicate_literal_limit" {
		return
	}
	spelling := m.text(node)
	if strings.HasSuffix(spelling, "u8") || strings.HasSuffix(spelling, "U8") {
		return
	}
	var value string
	var ok bool
	switch node.Kind() {
	case "string_literal":
		if strings.HasPrefix(spelling, `"`) && strings.HasSuffix(spelling, `"`) && len(spelling) >= 2 {
			value, ok = csharpQuotedString(spelling[1 : len(spelling)-1])
		}
	case "verbatim_string_literal":
		if strings.HasPrefix(spelling, `@"`) && strings.HasSuffix(spelling, `"`) && len(spelling) >= 3 {
			value, ok = csharpVerbatimString(spelling[2 : len(spelling)-1])
		}
	case "raw_string_literal":
		opening, closing := csharpChild(node, "raw_string_start"), csharpChild(node, "raw_string_end")
		if !opening.IsNull() && !closing.IsNull() && opening.EndByte() <= closing.StartByte() && m.text(opening) == m.text(closing) {
			value, ok = csharpRawString(m.source[opening.EndByte():closing.StartByte()])
		}
	}
	switch {
	case !ok:
		m.duplicateLiteralReason = "csharp_string_literal_unverified"
	case value == "":
	case len(m.duplicateLiterals) == maxDuplicateLiteralsPerFile:
		m.duplicateLiteralReason = "duplicate_literal_limit"
	default:
		m.duplicateLiterals = append(m.duplicateLiterals, duplicateLiteral{
			span: branchSpan{start: int(node.StartByte()), end: int(node.EndByte())}, value: value,
		})
	}
}

func csharpQuotedString(content string) (string, bool) {
	if strings.ContainsAny(content, "\r\n\u0085\u2028\u2029") {
		return "", false
	}
	if !strings.ContainsRune(content, '\\') {
		return content, true
	}
	var value strings.Builder
	var high rune
	for len(content) != 0 {
		plain, escape, found := strings.Cut(content, `\`)
		if high != 0 && plain != "" {
			return "", false
		}
		value.WriteString(plain)
		if !found {
			break
		}
		decoded, size, ok := csharpStringEscape(escape)
		if !ok {
			return "", false
		}
		content = escape[size:]
		if high != 0 {
			decoded, high = utf16.DecodeRune(high, decoded), 0
			if decoded == utf8.RuneError {
				return "", false
			}
		}
		if decoded >= 0xd800 && decoded <= 0xdbff {
			high = decoded
			continue
		}
		// A lone surrogate has no UTF-8 representation and cannot share the same key as U+FFFD.
		if !utf8.ValidRune(decoded) {
			return "", false
		}
		value.WriteRune(decoded)
	}
	return value.String(), high == 0
}

func csharpStringEscape(escape string) (rune, int, bool) {
	if escape == "" {
		return 0, 0, false
	}
	switch c := escape[0]; c {
	case '0':
		return 0, 1, true
	case 'a':
		return '\a', 1, true
	case 'b':
		return '\b', 1, true
	case 'e':
		return '\x1b', 1, true
	case 'f':
		return '\f', 1, true
	case 'n':
		return '\n', 1, true
	case 'r':
		return '\r', 1, true
	case 't':
		return '\t', 1, true
	case 'v':
		return '\v', 1, true
	case '\'', '"', '\\':
		return rune(c), 1, true
	case 'u':
		return csharpHexEscape(escape, 4, 4)
	case 'U':
		return csharpHexEscape(escape, 8, 8)
	case 'x':
		return csharpHexEscape(escape, 1, 4)
	default:
		return 0, 0, false
	}
}

func csharpHexEscape(escape string, minDigits, maxDigits int) (rune, int, bool) {
	var value uint32
	end := 1
	for end < min(len(escape), maxDigits+1) {
		c := escape[end]
		var digit byte
		switch {
		case c >= '0' && c <= '9':
			digit = c - '0'
		case c >= 'a' && c <= 'f':
			digit = c - 'a' + 10
		case c >= 'A' && c <= 'F':
			digit = c - 'A' + 10
		default:
			return rune(value), end, end > minDigits && value <= utf8.MaxRune
		}
		value = value*16 + uint32(digit)
		end++
	}
	return rune(value), end, end > minDigits && value <= utf8.MaxRune
}

func csharpVerbatimString(content string) (string, bool) {
	if !strings.ContainsRune(content, '"') {
		return content, true
	}
	var value strings.Builder
	for len(content) != 0 {
		plain, quotes, ok := strings.Cut(content, `"`)
		value.WriteString(plain)
		if !ok {
			break
		}
		if !strings.HasPrefix(quotes, `"`) {
			return "", false
		}
		value.WriteByte('"')
		content = quotes[1:]
	}
	return value.String(), true
}

const csharpLineBreaks = "\r\n\u0085\u2028\u2029"

func csharpRawString(content string) (string, bool) {
	opening, newline, body := csharpSplitLine(content)
	if newline == "" {
		return opening, true
	}
	lastBreak := strings.LastIndexAny(body, csharpLineBreaks)
	if lastBreak < 0 || strings.TrimFunc(opening, csharpRawSpace) != "" {
		return "", false
	}
	_, size := utf8.DecodeRuneInString(body[lastBreak:])
	indent := body[lastBreak+size:]
	if strings.TrimFunc(indent, csharpRawSpace) != "" {
		return "", false
	}
	var value strings.Builder
	previousNewline := ""
	for body != "" {
		line, newline, rest := csharpSplitLine(body)
		if newline == "" {
			break
		}
		trimmed, gotIndent := strings.CutPrefix(line, indent)
		if !gotIndent {
			if !strings.HasPrefix(indent, line) {
				return "", false
			}
			trimmed = ""
		}
		value.WriteString(previousNewline)
		value.WriteString(trimmed)
		previousNewline, body = newline, rest
	}
	return value.String(), true
}

func csharpSplitLine(content string) (line, newline, rest string) {
	end := strings.IndexAny(content, csharpLineBreaks)
	if end < 0 {
		return content, "", ""
	}
	_, size := utf8.DecodeRuneInString(content[end:])
	if strings.HasPrefix(content[end:], "\r\n") {
		size = 2
	}
	return content[:end], content[end : end+size], content[end+size:]
}

func csharpRawSpace(r rune) bool {
	return r == '\t' || r == '\v' || r == '\f' || unicode.Is(unicode.Zs, r)
}
