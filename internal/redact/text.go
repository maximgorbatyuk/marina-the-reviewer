// Package redact removes likely credentials before text enters retained diagnostics.
package redact

import (
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Text removes likely credentials before diagnostics or provider output are retained.
func Text(value string, tokens map[string]string) string {
	redacted, _ := redactText(value, tokens, true)
	return redacted
}

// StreamPrefix redacts the portion of value that cannot overlap a later credential match.
func StreamPrefix(value string, tokens map[string]string) (safe, pending string) {
	return redactText(value, tokens, false)
}

func redactText(value string, tokens map[string]string, final bool) (string, string) {
	secrets := []string{}
	decode := strings.Contains(value, `\u`)
	for _, token := range tokens {
		if token != "" {
			secrets = append(secrets, token)
			decode = decode || strings.ContainsAny(token, "\"\\/\b\f\n\r\t")
		}
	}
	if len(secrets) == 0 {
		return value, ""
	}

	cut := len(value)
	var spans []redactionSpan
	decoded := value
	var starts, ends []int
	for {
		spans = append(spans, tokenSpans(decoded, secrets, starts, ends)...)
		if !final {
			limit := len(decoded)
			if escape := strings.LastIndexByte(decoded, '\\'); escape >= 0 {
				suffix := decoded[escape:]
				if suffix == `\` || (strings.HasPrefix(suffix, `\u`) && len(suffix) < 6 &&
					strings.Trim(suffix[2:], "0123456789abcdefABCDEF") == "") {
					limit = escape
				}
			}
			// An escaped high surrogate can still combine with a later low surrogate.
			if limit >= 6 && decoded[limit-6:limit-4] == `\u` {
				if high, err := strconv.ParseUint(decoded[limit-4:limit], 16, 16); err == nil && high >= 0xd800 && high <= 0xdbff {
					limit -= 6
				}
			}
			for _, secret := range secrets {
				for size := min(len(secret)-1, limit); size > 0; size-- {
					if strings.HasSuffix(decoded[:limit], secret[:size]) {
						if start := limit - size; starts != nil {
							cut = min(cut, starts[start])
						} else {
							cut = min(cut, start)
						}
						break
					}
				}
			}
			if limit < len(decoded) {
				if starts != nil {
					cut = min(cut, starts[limit])
				} else {
					cut = min(cut, limit)
				}
			}
		}
		if (!decode && final) || !strings.Contains(decoded, `\`) {
			break
		}
		unescaped, localStarts, localEnds := decodeTextSpans(decoded)
		if unescaped == decoded {
			break
		}
		if starts != nil {
			for i := range localStarts {
				localStarts[i], localEnds[i] = starts[localStarts[i]], ends[localEnds[i]-1]
			}
		}
		decoded, starts, ends = unescaped, localStarts, localEnds
	}

	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	for i := len(spans) - 1; i >= 0; i-- {
		if span := spans[i]; span.start < cut && span.end > cut {
			cut = span.start
		}
	}
	var output strings.Builder
	copied := 0
	for _, span := range spans {
		if span.start >= cut {
			break
		}
		if span.end <= copied {
			continue
		}
		if span.start >= copied {
			output.WriteString(value[copied:span.start])
			output.WriteString("[REDACTED]")
		}
		copied = span.end
	}
	output.WriteString(value[copied:cut])
	return output.String(), value[cut:]
}

type redactionSpan struct{ start, end int }

func tokenSpans(value string, secrets []string, starts, ends []int) []redactionSpan {
	spans := []redactionSpan{}
	for _, secret := range secrets {
		position := 0
		for {
			index := strings.Index(value[position:], secret)
			if index < 0 {
				break
			}
			start := position + index
			end := start + len(secret)
			position = start + 1
			if starts != nil {
				start, end = starts[start], ends[end-1]
			}
			spans = append(spans, redactionSpan{start, end})
		}
	}
	return spans
}

func decodeTextSpans(value string) (string, []int, []int) {
	var decoded strings.Builder
	starts, ends := []int{}, []int{}
	for position := 0; position < len(value); {
		start := position
		character, size := utf8.DecodeRuneInString(value[position:])
		position += size
		if character == '\\' && position < len(value) {
			next := value[position]
			if next == 'u' && position+5 <= len(value) {
				if number, err := strconv.ParseUint(value[position+1:position+5], 16, 16); err == nil {
					character = rune(number)
					position += 5
					if utf16.IsSurrogate(character) && position+6 <= len(value) && value[position:position+2] == `\u` {
						if low, err := strconv.ParseUint(value[position+2:position+6], 16, 16); err == nil {
							if combined := utf16.DecodeRune(character, rune(low)); combined != utf8.RuneError {
								character = combined
								position += 6
							}
						}
					}
				}
			} else if replacement, ok := map[byte]rune{'"': '"', '\\': '\\', '/': '/', 'b': '\b', 'f': '\f', 'n': '\n', 'r': '\r', 't': '\t'}[next]; ok {
				character = replacement
				position++
			}
		}
		text := string(character)
		decoded.WriteString(text)
		for range len(text) {
			starts = append(starts, start)
			ends = append(ends, position)
		}
	}
	return decoded.String(), starts, ends
}
