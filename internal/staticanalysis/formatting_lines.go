package staticanalysis

import (
	"context"
	"strings"
	"unicode/utf8"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const limitedTextComparison = "limited_text_comparison"

type textLimits map[RuleID]string

func unalignedTextLimits() textLimits {
	return textLimits{
		MaxLineLength:            limitedTextComparison,
		TrailingWhitespace:       limitedTextComparison,
		MaxConsecutiveBlankLines: limitedTextComparison,
	}
}

func (edits *textEdits) prepare(
	ctx context.Context, base *string, hunks []review.Hunk, moves []textMove, matchGoReflows bool,
) bool {
	for i := range edits.matches {
		edits.matches[i] = newTextLine
	}
	if base != nil {
		before, complete, err := physicalTextLines(ctx, *base)
		if err != nil || !complete {
			return false
		}
		edits.before = before
		edits.used = make([]bool, len(before))
		if !edits.align(ctx, hunks) {
			return false
		}
	}
	edits.matchCrossFileMoves(ctx, moves)
	if base == nil {
		return true
	}
	edits.matchMovedLines(ctx)
	for _, block := range edits.changed {
		if ctx.Err() != nil {
			return false
		}
		matchReindentedLines(ctx, edits, block)
		if matchGoReflows {
			matchReflowedGoLiterals(ctx, edits, block)
		}
		edits.matchReplacements(block)
	}
	return true
}

func textFinalNewlineFinding(base *string, head string, lines []textLine, rule RuleSettings) []Finding {
	if !rule.Enabled || !missingFinalNewline(head) || base != nil && missingFinalNewline(*base) {
		return nil
	}
	number, column := len(lines), 1
	if number == 0 {
		// The line budget does not prevent locating the last character in the pinned source.
		number = strings.Count(head, "\n") + 1
		column += utf8.RuneCountInString(head[strings.LastIndexByte(head, '\n')+1:])
	} else {
		column += lines[number-1].width
	}
	return []Finding{{
		RuleID: MissingFinalNewline, Severity: rule.Severity,
		Range: textLineRange(number, column, column), Message: "File is missing a final newline",
	}}
}

func (edits *textEdits) lineFindings(ctx context.Context, policy Policy, language Language,
	findings []Finding) ([]Finding, textLimits) {
	maxLength := policy.Rule(language, MaxLineLength)
	trailing := policy.Rule(language, TrailingWhitespace)
	limits := textLimits{}
	for index := range edits.after {
		if ctx.Err() != nil {
			break
		}
		findings = edits.lineLengthFindings(index, maxLength, limits, findings)
		findings = edits.trailingSpaceFindings(index, trailing, limits, findings)
	}
	return findings, limits
}

func (edits *textEdits) lineLengthFindings(
	index int, rule RuleSettings, limits textLimits, findings []Finding,
) []Finding {
	width := edits.after[index].width
	if !rule.Enabled || width <= rule.Threshold {
		return findings
	}
	var previousWidth *int
	matched := edits.matches[index]
	if prior, ok := edits.reflowOrigins[index]; ok {
		matched = prior
	}
	if matched >= 0 {
		oldWidth := edits.before[matched].width
		if width <= oldWidth {
			return findings
		}
		previousWidth = &oldWidth
	}
	if !edits.proven(index, matched, MaxLineLength, limits, len(findings)) {
		return findings
	}
	pos := textLineRange(index+1, rule.Threshold+1, width+1)
	return append(findings, measuredFinding(MaxLineLength, rule, pos,
		"Line exceeds the maximum length", width, previousWidth))
}

func (edits *textEdits) trailingSpaceFindings(
	index int, rule RuleSettings, limits textLimits, findings []Finding,
) []Finding {
	line := edits.after[index]
	if !rule.Enabled || line.trailing == 0 {
		return findings
	}
	if matched := edits.matches[index]; matched >= 0 && edits.before[matched].trailing != 0 {
		return findings
	}
	if !edits.proven(index, edits.matches[index], TrailingWhitespace, limits, len(findings)) {
		return findings
	}
	return append(findings, Finding{
		RuleID: TrailingWhitespace, Severity: rule.Severity,
		Range:   textLineRange(index+1, line.width-line.trailing+1, line.width+1),
		Message: "Line ends with spaces or tabs",
	})
}

func (edits *textEdits) proven(index, matched int, id RuleID, limits textLimits, count int) bool {
	if count >= maxAnalyzerFindingsPerFile {
		limits[id] = limitedTextComparison
		return false
	}
	if matched != ambiguousTextLine {
		return true
	}
	bounds, known := edits.ambiguousBounds[index]
	longer := id == MaxLineLength && edits.after[index].width > bounds.maxWidth
	newSpaces := id == TrailingWhitespace && !bounds.trailing
	if known && (longer || newSpaces) {
		return true
	}
	limits[id] = limitedTextComparison
	return false
}

func (edits *textEdits) blankRunFindings(ctx context.Context, rule RuleSettings,
	findings []Finding) ([]Finding, bool) {
	if !rule.Enabled {
		return findings, true
	}
	baseRuns := edits.baseBlankRuns(ctx)
	headRuns, claims := edits.headBlankRuns(ctx, baseRuns)
	complete := true
	for _, run := range headRuns {
		if ctx.Err() != nil {
			return findings, false
		}
		length := run.end - run.start
		if length <= rule.Threshold {
			continue
		}
		previous, disputed, ambiguous := edits.previousBlankRun(baseRuns, run, claims)
		if previous >= length {
			continue
		}
		if ambiguous || disputed >= length {
			complete = false
			continue
		}
		if len(findings) == maxAnalyzerFindingsPerFile {
			return findings, false
		}
		findings = append(findings, edits.blankRunFinding(rule, run, previous, disputed))
	}
	return findings, complete
}

func (edits *textEdits) blankRunFinding(rule RuleSettings, run textHeadBlankRun, previous, disputed int) Finding {
	var measuredBase *int
	if previous > 0 && previous >= disputed {
		measuredBase = &previous
	}
	pos := Range{
		StartLine: run.start + rule.Threshold + 1, StartColumn: 1,
		EndLine: run.end, EndColumn: edits.after[run.end-1].width + 1,
	}
	return measuredFinding(MaxConsecutiveBlankLines, rule, pos,
		"Blank line run exceeds the maximum length", run.end-run.start, measuredBase)
}
