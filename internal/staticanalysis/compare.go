package staticanalysis

import (
	"context"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const (
	newTextLine       = -1
	ambiguousTextLine = -2
)

type textEdits struct {
	before, after   []textLine
	matches         []int
	used            []bool
	changed         []textEdit
	ambiguousBounds map[int]textLineBounds
	reflowOrigins   map[int]int
}

type textEdit struct {
	beforeStart, beforeEnd int
	afterStart, afterEnd   int
}

type textLineBounds struct {
	maxWidth int
	trailing bool
}

type textComparison struct {
	base  *string
	head  string
	hunks []review.Hunk
	moves []textMove
}

func compareText(
	ctx context.Context, policy Policy, language Language, comparison textComparison,
) ([]Finding, textLimits, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if comparison.head == "" || comparison.base != nil && *comparison.base == comparison.head {
		return nil, nil, nil
	}
	after, complete, err := physicalTextLines(ctx, comparison.head)
	if err != nil {
		return nil, nil, err
	}
	findings := textFinalNewlineFinding(
		comparison.base, comparison.head, after, policy.Rule(language, MissingFinalNewline),
	)
	if !complete {
		return findings, unalignedTextLimits(), ctx.Err()
	}
	edits := textEdits{after: after, matches: make([]int, len(after))}
	matchGoReflows := language == Go && policy.Rule(language, MaxLineLength).Enabled
	if !edits.prepare(ctx, comparison.base, comparison.hunks, comparison.moves, matchGoReflows) {
		return findings, unalignedTextLimits(), ctx.Err()
	}
	findings, limits := edits.lineFindings(ctx, policy, language, findings)
	if ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	findings, blanksComplete := edits.blankRunFindings(ctx, policy.Rule(language, MaxConsecutiveBlankLines), findings)
	if !blanksComplete {
		limits[MaxConsecutiveBlankLines] = limitedTextComparison
	}
	return findings, limits, ctx.Err()
}

type textMove struct {
	head      Range
	before    []textLine
	uncertain bool
}

func (edits *textEdits) matchCrossFileMoves(ctx context.Context, moves []textMove) {
	for _, move := range moves {
		if ctx.Err() != nil {
			return
		}
		start, end := textRangeLines(move.head, len(edits.after))
		if start >= end {
			continue
		}
		if move.uncertain {
			for i := start; i < end; i++ {
				if edits.matches[i] == newTextLine {
					edits.matches[i] = ambiguousTextLine
				}
			}
			continue
		}
		edits.matchMovedRegion(ctx, start, end, move.before)
	}
}

func (edits *textEdits) matchMovedRegion(ctx context.Context, start, end int, before []textLine) {
	normalized := func(lines []textLine) []textLine {
		normalizedLines := slices.Clone(lines)
		for i := range normalizedLines {
			normalizedLines[i].value = strings.Trim(normalizedLines[i].value, " \t")
		}
		return normalizedLines
	}
	fragment := textEdits{
		before: normalized(before), after: normalized(edits.after[start:end]),
		matches: make([]int, end-start), used: make([]bool, len(before)),
	}
	for i := range fragment.matches {
		fragment.matches[i] = newTextLine
	}
	if len(fragment.before) == len(fragment.after) {
		for i, line := range fragment.after {
			if line.value == fragment.before[i].value {
				fragment.match(i, i)
			}
		}
	}
	fragment.matchMovedLines(ctx)
	if ctx.Err() != nil {
		return
	}
	fragment.matchMovedReplacements(ctx)
	// Keep imported blank runs separate from the original file and other moves.
	edits.before = append(edits.before, textLine{width: 1})
	edits.used = append(edits.used, true)
	offset := len(edits.before)
	edits.before = append(edits.before, before...)
	for range before {
		edits.used = append(edits.used, true)
	}
	for i, old := range fragment.matches {
		if old >= 0 && edits.matches[start+i] == newTextLine {
			edits.matches[start+i] = offset + old
		}
	}
}

func (edits *textEdits) matchMovedReplacements(ctx context.Context) {
	for i, matched := range edits.matches {
		if ctx.Err() != nil {
			return
		}
		if matched != newTextLine {
			continue
		}
		previous, next := -1, len(edits.before)
		if i > 0 {
			previous = edits.matches[i-1]
			if previous < 0 {
				continue
			}
		}
		if i+1 < len(edits.matches) {
			next = edits.matches[i+1]
		}
		// The surrounding matches must leave exactly one unused source line.
		if next == previous+2 && !edits.used[previous+1] {
			edits.match(previous+1, i)
		}
	}
}

func textRangeLines(span Range, size int) (int, int) {
	end := span.EndLine
	if span.EndColumn == 1 && span.EndLine > span.StartLine {
		end--
	}
	return max(0, span.StartLine-1), min(size, end)
}

func (edits *textEdits) match(before, after int) {
	edits.matches[after] = before
	edits.used[before] = true
}

func hunkTextOffset(start, count int) int {
	if count == 0 {
		return start
	}
	return start - 1
}

func (edits *textEdits) align(ctx context.Context, hunks []review.Hunk) bool {
	before, after := 0, 0
	for _, hunk := range hunks {
		beforeStart := hunkTextOffset(hunk.OldStart, hunk.OldCount)
		afterStart := hunkTextOffset(hunk.NewStart, hunk.NewCount)
		if !edits.matchUnchanged(ctx, before, beforeStart, after, afterStart) {
			return false
		}
		before, after = beforeStart, afterStart
		edit := textEdit{beforeStart: before, afterStart: after}
		for _, row := range hunk.Lines {
			if ctx.Err() != nil || row == "" {
				return false
			}
			switch row[0] {
			case ' ':
				edits.pushEdit(edit, before, after)
				if !edits.matchUnchanged(ctx, before, before+1, after, after+1) {
					return false
				}
				before++
				after++
				edit = textEdit{beforeStart: before, afterStart: after}
			case '-':
				if !matchesTextPatchLine(edits.before, before, row[1:]) {
					return false
				}
				before++
			case '+':
				if !matchesTextPatchLine(edits.after, after, row[1:]) {
					return false
				}
				after++
			default:
				return false
			}
		}
		if before-beforeStart != hunk.OldCount || after-afterStart != hunk.NewCount {
			return false
		}
		edits.pushEdit(edit, before, after)
	}
	return edits.matchUnchanged(ctx, before, len(edits.before), after, len(edits.after))
}

func matchesTextPatchLine(lines []textLine, index int, text string) bool {
	return index < len(lines) && (lines[index].value == text || lines[index].value == strings.TrimSuffix(text, "\r"))
}

func (edits *textEdits) pushEdit(edit textEdit, before, after int) {
	if edit.beforeStart != before || edit.afterStart != after {
		edit.beforeEnd, edit.afterEnd = before, after
		edits.changed = append(edits.changed, edit)
	}
}

func (edits *textEdits) matchUnchanged(ctx context.Context, before, beforeEnd, after, afterEnd int) bool {
	if beforeEnd < before || afterEnd < after || beforeEnd > len(edits.before) || afterEnd > len(edits.after) ||
		beforeEnd-before != afterEnd-after {
		return false
	}
	for before < beforeEnd {
		if ctx.Err() != nil || edits.before[before].value != edits.after[after].value {
			return false
		}
		edits.match(before, after)
		before++
		after++
	}
	return true
}

type textLineOccurrences struct{ before, after []int }

func (edits *textEdits) matchMovedLines(ctx context.Context) {
	groups := make(map[string]textLineOccurrences)
	for before, line := range edits.before {
		if ctx.Err() != nil {
			return
		}
		if !edits.used[before] && line.value != "" {
			group := groups[line.value]
			group.before = append(group.before, before)
			groups[line.value] = group
		}
	}
	for after, line := range edits.after {
		if ctx.Err() != nil {
			return
		}
		if group, exists := groups[line.value]; exists && edits.matches[after] == newTextLine {
			group.after = append(group.after, after)
			groups[line.value] = group
		}
	}
	for _, group := range groups {
		if ctx.Err() != nil {
			return
		}
		edits.matchMovedGroup(ctx, group)
	}
}

type textLineNeighbors struct {
	before, after  string
	atStart, atEnd bool
}

func neighborsOf(lines []textLine, i int) textLineNeighbors {
	neighbors := textLineNeighbors{atStart: i == 0, atEnd: i+1 == len(lines)}
	if !neighbors.atStart {
		neighbors.before = lines[i-1].value
	}
	if !neighbors.atEnd {
		neighbors.after = lines[i+1].value
	}
	return neighbors
}

func (edits *textEdits) matchMovedGroup(ctx context.Context, group textLineOccurrences) {
	if len(group.after) == 0 {
		return
	}
	if len(group.before) == 1 && len(group.after) == 1 {
		edits.match(group.before[0], group.after[0])
		return
	}
	// Preserve the location of new copies when the neighbors identify old occurrences.
	byNeighbors := make(map[textLineNeighbors]textLineOccurrences)
	for _, i := range group.before {
		if ctx.Err() != nil {
			return
		}
		neighbors := neighborsOf(edits.before, i)
		occurrences := byNeighbors[neighbors]
		occurrences.before = append(occurrences.before, i)
		byNeighbors[neighbors] = occurrences
	}
	for _, i := range group.after {
		if ctx.Err() != nil {
			return
		}
		neighbors := neighborsOf(edits.after, i)
		occurrences := byNeighbors[neighbors]
		occurrences.after = append(occurrences.after, i)
		byNeighbors[neighbors] = occurrences
	}
	for _, occurrences := range byNeighbors {
		if len(occurrences.before) == 1 && len(occurrences.after) == 1 {
			edits.match(occurrences.before[0], occurrences.after[0])
		}
	}
	before := slices.DeleteFunc(group.before, func(i int) bool { return edits.used[i] })
	after := slices.DeleteFunc(group.after, func(i int) bool { return edits.matches[i] != newTextLine })
	if len(before) == 0 {
		return
	}
	if len(after) > len(before) {
		for _, i := range before {
			edits.used[i] = true
		}
		for _, i := range after {
			edits.matches[i] = ambiguousTextLine
		}
		return
	}
	for i, index := range after {
		edits.match(before[i], index)
	}
}

func (edits *textEdits) matchReplacements(block textEdit) {
	var before, after []int
	for i := block.beforeStart; i < block.beforeEnd; i++ {
		if !edits.used[i] {
			before = append(before, i)
		}
	}
	if len(before) == 0 {
		return
	}
	for i := block.afterStart; i < block.afterEnd; i++ {
		if edits.matches[i] == newTextLine {
			after = append(after, i)
		}
	}
	if len(after) == 0 {
		return
	}
	if len(before) == 1 && len(after) == 1 {
		edits.match(before[0], after[0])
		return
	}
	// Changed lines can be reordered within a replacement, even when its size stays the same.
	var bounds textLineBounds
	for _, i := range before {
		bounds.maxWidth = max(bounds.maxWidth, edits.before[i].width)
		bounds.trailing = bounds.trailing || edits.before[i].trailing > 0
	}
	if edits.ambiguousBounds == nil {
		edits.ambiguousBounds = make(map[int]textLineBounds)
	}
	for _, i := range after {
		edits.matches[i] = ambiguousTextLine
		edits.ambiguousBounds[i] = bounds
	}
}

type textBlankRun struct {
	start   int
	length  int
	matched bool
}

type textHeadBlankRun struct {
	start, end    int
	anchors       [2]int
	inheritedFrom int
}

func (edits *textEdits) baseBlankRuns(ctx context.Context) []textBlankRun {
	matched := make([]bool, len(edits.before))
	for after, before := range edits.matches {
		if ctx.Err() != nil {
			return nil
		}
		if before >= 0 && edits.after[after].blank() {
			matched[before] = true
		}
	}
	runs := make([]textBlankRun, len(edits.before))
	for start := 0; start < len(edits.before); {
		if ctx.Err() != nil {
			return nil
		}
		if !edits.before[start].blank() {
			start++
			continue
		}
		run := textBlankRun{start: start}
		end := start
		for end < len(edits.before) && edits.before[end].blank() {
			run.matched = run.matched || matched[end]
			end++
		}
		run.length = end - start
		for i := start; i < end; i++ {
			runs[i] = run
		}
		start = end
	}
	return runs
}

func (edits *textEdits) headBlankRuns(ctx context.Context, baseRuns []textBlankRun) ([]textHeadBlankRun, map[int]int) {
	var runs []textHeadBlankRun
	claims := make(map[int]int)
	lastClaim := make([]int, len(baseRuns))
	for start := 0; start < len(edits.after); {
		if ctx.Err() != nil {
			return nil, nil
		}
		if !edits.after[start].blank() {
			start++
			continue
		}
		run := textHeadBlankRun{start: start, anchors: [2]int{-1, -1}, inheritedFrom: -1}
		end := start
		for end < len(edits.after) && edits.after[end].blank() {
			if ctx.Err() != nil {
				return nil, nil
			}
			baseStart := -1
			if before := edits.matches[end]; before >= 0 && baseRuns[before].length > 0 {
				baseStart = baseRuns[before].start
				if lastClaim[baseStart] != start+1 {
					lastClaim[baseStart] = start + 1
					claims[baseStart]++
				}
			}
			if end == start {
				run.inheritedFrom = baseStart
			} else if run.inheritedFrom != baseStart {
				run.inheritedFrom = -1
			}
			end++
		}
		run.end = end
		if start > 0 {
			if left := edits.matches[start-1]; left >= 0 && left+1 < len(baseRuns) {
				run.anchors[0] = blankAnchor(baseRuns[left+1])
			}
		}
		if end < len(edits.matches) {
			if right := edits.matches[end]; right > 0 {
				if anchor := blankAnchor(baseRuns[right-1]); anchor != run.anchors[0] {
					run.anchors[1] = anchor
				}
			}
		}
		for _, anchor := range run.anchors {
			if anchor >= 0 {
				claims[anchor]++
			}
		}
		runs = append(runs, run)
		start = end
	}
	return runs, claims
}

func blankAnchor(run textBlankRun) int {
	if run.length == 0 || run.matched {
		return -1
	}
	return run.start
}

func (edits *textEdits) previousBlankRun(baseRuns []textBlankRun, run textHeadBlankRun, claims map[int]int) (previous, disputed int, ambiguous bool) {
	for _, i := range edits.matches[run.start:run.end] {
		if i >= 0 && baseRuns[i].length > 0 {
			base := baseRuns[i]
			// Splitting old blank lines is an improvement unless a part also gains new blank lines.
			if claims[base.start] == 1 || run.inheritedFrom == base.start {
				previous = max(previous, base.length)
			} else {
				disputed = max(disputed, base.length)
			}
		}
		ambiguous = ambiguous || i == ambiguousTextLine
	}
	// One old blank run cannot explain two blocks that are both present in Head.
	for _, anchor := range run.anchors {
		if anchor >= 0 {
			if claims[anchor] == 1 {
				previous = max(previous, baseRuns[anchor].length)
			} else {
				disputed = max(disputed, baseRuns[anchor].length)
			}
		}
	}
	return previous, disputed, ambiguous
}
