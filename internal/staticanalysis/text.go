package staticanalysis

import (
	"context"
	"strings"
)

const (
	maxTextLines    = 1 << 18
	maxTextFindings = 4096
)

type textLine struct {
	value    string
	width    int
	trailing int
}

func (line textLine) blank() bool { return line.width == line.trailing }

func physicalTextLines(ctx context.Context, source string) ([]textLine, bool, error) {
	var lines []textLine
	start, width, trailing, beforeCR := 0, 0, 0, 0
	nextCheck := 0
	for offset, r := range source {
		if offset >= nextCheck {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			nextCheck = offset + 4096
		}
		if r == '\n' {
			if len(lines) == maxTextLines {
				return nil, false, nil
			}
			end := offset
			if end > start && source[end-1] == '\r' {
				end--
				width--
				trailing = beforeCR
			}
			lines = append(lines, textLine{value: source[start:end], width: width, trailing: trailing})
			start, width, trailing = offset+1, 0, 0
			continue
		}
		width++
		switch r {
		case ' ', '\t':
			trailing++
		case '\r':
			beforeCR, trailing = trailing, 0
		default:
			trailing = 0
		}
	}
	if start < len(source) {
		if len(lines) == maxTextLines {
			return nil, false, nil
		}
		lines = append(lines, textLine{value: source[start:], width: width, trailing: trailing})
	}
	return lines, true, ctx.Err()
}

func textLineRange(line, start, end int) Range {
	return Range{StartLine: line, StartColumn: start, EndLine: line, EndColumn: end}
}

func measuredTextFinding(id RuleID, rule RuleSettings, pos Range, message string, head int, base *int) Finding {
	finding := Finding{
		RuleID: id, Severity: rule.Severity, Range: pos, Message: message,
		Base: base, Head: &head, Threshold: &Threshold{Kind: UpperBound, Value: rule.Threshold},
	}
	if base != nil {
		delta := head - *base
		finding.Delta = &delta
	}
	return finding
}

func missingFinalNewline(source string) bool {
	return source != "" && !strings.HasSuffix(source, "\n")
}
