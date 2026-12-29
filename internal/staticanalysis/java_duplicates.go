package staticanalysis

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

func javaStringLiteral(spelling string) (string, bool) {
	if !utf8.ValidString(spelling) || len(spelling) < 2 || spelling[0] != '"' || spelling[len(spelling)-1] != '"' {
		return "", false
	}
	textBlock := strings.HasPrefix(spelling, `"""`)
	content := spelling[1 : len(spelling)-1]
	if textBlock {
		if len(spelling) < 6 || !strings.HasSuffix(spelling, `"""`) {
			return "", false
		}
		opening, body, ok := strings.Cut(spelling[3:len(spelling)-3], "\n")
		if !ok || strings.Trim(opening, " \t\f\r") != "" {
			return "", false
		}
		content = javaTextBlockContent(strings.ReplaceAll(body, "\r\n", "\n"))
	} else if strings.ContainsAny(content, "\r\n") {
		return "", false
	}
	if !strings.ContainsRune(content, '\\') {
		return content, true
	}
	var value strings.Builder
	for len(content) != 0 {
		plain, escape, found := strings.Cut(content, `\`)
		value.WriteString(plain)
		if !found {
			break
		}
		if len(escape) == 0 {
			return "", false
		}
		content = escape[1:]
		switch c := escape[0]; c {
		case 'b':
			value.WriteByte('\b')
		case 't':
			value.WriteByte('\t')
		case 'n':
			value.WriteByte('\n')
		case 'f':
			value.WriteByte('\f')
		case 'r':
			value.WriteByte('\r')
		case 's':
			value.WriteByte(' ')
		case '\'', '"', '\\':
			value.WriteByte(c)
		case '\n':
			if !textBlock {
				return "", false
			}
		case '0', '1', '2', '3', '4', '5', '6', '7':
			digitLimit := 1
			if c <= '3' {
				digitLimit = 2
			}
			code := rune(c - '0')
			for digitLimit > 0 && len(content) > 0 && content[0] >= '0' && content[0] <= '7' {
				code = code*8 + rune(content[0]-'0')
				content = content[1:]
				digitLimit--
			}
			value.WriteRune(code)
		default:
			return "", false
		}
	}
	return value.String(), true
}

func javaTextBlockContent(body string) string {
	// The closing delimiter's own line participates in the incidental indentation.
	indent := len(body)
	for line := range strings.SplitSeq(body, "\n") {
		prefix := line[:len(line)-len(strings.TrimLeftFunc(line, javaTextBlockSpace))]
		if len(prefix) != len(line) {
			indent = min(indent, utf8.RuneCountInString(prefix))
		}
	}
	lastLine := body[strings.LastIndexByte(body, '\n')+1:]
	if strings.TrimLeftFunc(lastLine, javaTextBlockSpace) == "" {
		indent = min(indent, utf8.RuneCountInString(lastLine))
	}
	var content strings.Builder
	first := true
	for line := range strings.SplitSeq(body, "\n") {
		if !first {
			content.WriteByte('\n')
		}
		first = false
		for range indent {
			r, bytes := utf8.DecodeRuneInString(line)
			if !javaTextBlockSpace(r) {
				break
			}
			line = line[bytes:]
		}
		content.WriteString(strings.TrimRightFunc(line, javaTextBlockSpace))
	}
	return content.String()
}

func javaTextBlockSpace(r rune) bool {
	switch r {
	case '\u0085', '\u00a0', '\u2007', '\u202f':
		return false
	case '\x1c', '\x1d', '\x1e', '\x1f':
		return true
	default:
		return unicode.IsSpace(r)
	}
}
