package staticanalysis

import (
	"cmp"
	"slices"
	"sort"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const (
	// A fixed window bounds the number of shorter seeds even for large line minimums.
	duplicateSeedTokens     = 16
	maxDuplicateSeedHits    = 8
	maxDuplicateSeedWork    = maxDuplicateComparisons / 64
	maxDuplicateBlockGroups = 8192
	maxDuplicateAlignments  = 1 << 16
)

type duplicateSeed struct {
	file     *duplicateFile
	start    int
	required int
}

type duplicateSeeds map[duplicateKey][]duplicateSeed

type duplicateBlockRegion struct {
	start, end int
}

type duplicateMethodRange struct {
	duplicateOccurrence
	parent int
}

type duplicateBlockAlignment struct {
	left, right *duplicateFile
	delta       int
}

type duplicateBlockIndex struct {
	powers            []uint64
	budget            *duplicateBudget
	minimum, seedSize int
	regions           map[*duplicateFile][]duplicateBlockRegion
	methods           map[*duplicateFile][]duplicateMethodRange
	groups            []*duplicateGroup
	byKey             map[duplicateKey][]*duplicateGroup
	seen              map[duplicateBlockAlignment]duplicateBlockRegion
	spans             map[duplicateBlockSpan]bool
	limited           bool
}

type duplicateBlockSpan struct {
	group      *duplicateGroup
	file       *duplicateFile
	start, end int
}

func duplicateBlocks(
	files [2][]*duplicateFile, powers []uint64, methods map[*duplicateFile][]duplicateOccurrence,
	minimum int, budget *duplicateBudget,
) ([]*duplicateGroup, bool) {
	index := duplicateBlockIndex{
		powers: powers, budget: budget, minimum: minimum, seedSize: duplicateSeedTokens,
		regions: map[*duplicateFile][]duplicateBlockRegion{},
		methods: duplicateMethodRanges(methods), byKey: map[duplicateKey][]*duplicateGroup{},
		seen: map[duplicateBlockAlignment]duplicateBlockRegion{}, spans: map[duplicateBlockSpan]bool{},
	}
	// Only Head matches can produce findings. Keep Base candidates for those
	// matches so an unrelated corpus cannot fill the Base seed index.
	index.compareWithin(budget.left-budget.left/3, func() {
		index.compareHead(index.scan(files[review.Head], review.Head, nil))
	})
	if len(index.groups) != 0 && budget.left > 0 {
		keys := make(map[duplicateKey]bool, len(index.groups))
		for _, group := range index.groups {
			example := group.after[0]
			size := min(index.seedSize, example.end-example.start)
			keys[example.file.key(example.start, example.start+size, index.powers)] = true
		}
		base := index.scan(files[review.Base], review.Base, keys)
		index.indexBase(base)
	}
	return index.groups, index.limited || budget.left < 0
}

func (file *duplicateFile) duplicateRegions() []duplicateBlockRegion {
	var bodies []duplicateBlockRegion
	for _, function := range file.source.metrics.functions {
		if !function.duplicateBody.valid() {
			continue
		}
		start, end := file.tokenSpan(function.duplicateBody)
		bodies = append(bodies, duplicateBlockRegion{start, end})
	}
	for _, initializer := range file.source.metrics.javaInitializers {
		start, end := file.tokenSpan(initializer)
		bodies = append(bodies, duplicateBlockRegion{start, end})
	}
	slices.SortFunc(bodies, func(a, b duplicateBlockRegion) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
	if file.source.language == Java {
		return file.executableDuplicateRegions(bodies)
	}
	cuts := []int{0, file.tokenCount()}
	excluded := make([]duplicateBlockRegion, 0, len(file.source.metrics.duplicateBlockExcluded))
	for _, span := range file.source.metrics.duplicateBlockExcluded {
		start, end := file.tokenSpan(span)
		if start < end {
			excluded = append(excluded, duplicateBlockRegion{start, end})
			cuts = append(cuts, start, end)
		}
	}
	outerEnd := 0
	for _, body := range bodies {
		start, end := body.start, body.end
		if start < outerEnd {
			continue
		}
		// A nested callable is part of its enclosing declaration's token sequence.
		outerEnd = end
		if start < end && file.tokenLexeme(start).value == "{" {
			start++
		}
		if end > start && file.tokenLexeme(end-1).value == "}" {
			end--
		}
		cuts = append(cuts, start, end)
	}
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	slices.SortFunc(excluded, func(a, b duplicateBlockRegion) int { return cmp.Compare(a.start, b.start) })
	regions := make([]duplicateBlockRegion, 0, len(cuts)-1)
	for i := 1; i < len(cuts); i++ {
		start, end := cuts[i-1], cuts[i]
		for len(excluded) != 0 && excluded[0].end <= start {
			excluded = excluded[1:]
		}
		if len(excluded) == 0 || excluded[0].start >= end {
			regions = append(regions, duplicateBlockRegion{start, end})
		}
	}
	return regions
}

func (file *duplicateFile) executableDuplicateRegions(bodies []duplicateBlockRegion) []duplicateBlockRegion {
	regions := bodies[:0]
	outerEnd := 0
	for _, body := range bodies {
		start, end := body.start, body.end
		if start < outerEnd || start >= end {
			continue
		}
		outerEnd = end
		if file.tokenLexeme(start).value == "{" {
			start++
		}
		if end > start && file.tokenLexeme(end-1).value == "}" {
			end--
		}
		if start < end {
			regions = append(regions, duplicateBlockRegion{start, end})
		}
	}
	return regions
}

func (index *duplicateBlockIndex) containing(seed duplicateSeed) duplicateBlockRegion {
	regions := index.regions[seed.file]
	i := sort.Search(len(regions), func(i int) bool { return regions[i].end > seed.start })
	return regions[i]
}

func (index *duplicateBlockIndex) compare(left, right duplicateSeed, rightRegion duplicateBlockRegion, seedSize int) {
	alignment := duplicateBlockAlignment{left.file, right.file, right.start - left.start}
	prior := index.seen[alignment]
	if prior.start <= right.start && right.start < prior.end {
		return
	}
	leftRegion := index.containing(left)
	match := index.matchingTokens(left, right, leftRegion, rightRegion, seedSize)
	if match.end == 0 || index.budget.left < 0 {
		return
	}
	if prior.end != 0 || len(index.seen) < maxDuplicateAlignments {
		index.seen[alignment] = duplicateBlockRegion{right.start + match.start, right.start + match.end}
	} else {
		index.limited = true
	}
	match = trimDuplicateMatch(left, right, leftRegion, rightRegion, match)
	if match.start < match.end {
		a := left.file.blockOccurrence(left.start+match.start, left.start+match.end)
		b := right.file.blockOccurrence(right.start+match.start, right.start+match.end)
		index.recordBlockPair(a, b)
	}
}

func (index *duplicateBlockIndex) matchingTokens(
	left, right duplicateSeed, leftRegion, rightRegion duplicateBlockRegion, seedSize int,
) duplicateBlockRegion {
	sameFile := left.file == right.file
	distance := right.start - left.start
	if sameFile && distance < seedSize {
		return duplicateBlockRegion{}
	}
	high := 0
	for ; high < seedSize; high++ {
		if !index.sameToken(left, right, high) {
			return duplicateBlockRegion{}
		}
	}
	maximum := min(leftRegion.end-left.start, rightRegion.end-right.start)
	if sameFile {
		maximum = min(maximum, distance)
	}
	for high < maximum && index.sameToken(left, right, high) {
		high++
	}
	minimum := max(leftRegion.start-left.start, rightRegion.start-right.start)
	if sameFile {
		minimum = max(minimum, high-distance)
	}
	low := 0
	for low > minimum && index.sameToken(left, right, low-1) {
		low--
	}
	return duplicateBlockRegion{low, high}
}

func trimDuplicateMatch(
	left, right duplicateSeed, leftRegion, rightRegion, match duplicateBlockRegion,
) duplicateBlockRegion {
	for match.start < match.end &&
		(!duplicateBlockStart(left, leftRegion, match.start) || !duplicateBlockStart(right, rightRegion, match.start)) {
		match.start++
	}
	for match.end > match.start &&
		(!duplicateBlockEnd(left, leftRegion, match.end) || !duplicateBlockEnd(right, rightRegion, match.end)) {
		match.end--
	}
	return match
}

func (index *duplicateBlockIndex) recordBlockPair(a, b duplicateOccurrence) {
	if a.lines < index.minimum || b.lines < index.minimum || index.duplicateMethodPair(a, b) {
		return
	}
	key := a.file.key(a.start, a.end, index.powers)
	group := duplicateTokenGroup(index.byKey[key], a, index.budget)
	if index.budget.left < 0 {
		return
	}
	if group == nil {
		group = &duplicateGroup{}
		index.byKey[key] = append(index.byKey[key], group)
		index.groups = append(index.groups, group)
	}
	for _, occurrence := range [...]duplicateOccurrence{a, b} {
		span := duplicateBlockSpan{group, occurrence.file, occurrence.start, occurrence.end}
		if !index.spans[span] {
			index.spans[span] = true
			group.after = append(group.after, occurrence)
		}
	}
}

func (index *duplicateBlockIndex) sameToken(a, b duplicateSeed, offset int) bool {
	return index.budget.take() && duplicateTokensEqual(a.file.tokenLexeme(a.start+offset), b.file.tokenLexeme(b.start+offset))
}

func duplicateBlockStart(seed duplicateSeed, region duplicateBlockRegion, offset int) bool {
	i := seed.start + offset
	return i == region.start || duplicateStatementEnd(seed.file.tokenLexeme(i-1)) || seed.file.tokenLexeme(i-1).value == "{"
}

func duplicateBlockEnd(seed duplicateSeed, region duplicateBlockRegion, offset int) bool {
	i := seed.start + offset
	return i == region.end || duplicateStatementEnd(seed.file.tokenLexeme(i-1))
}

func duplicateStatementEnd(token duplicateToken) bool {
	return token.endStatement || token.value == ";" || token.value == "}"
}

func (file *duplicateFile) blockOccurrence(start, end int) duplicateOccurrence {
	first, last := file.tokenLexeme(start), file.tokenLexeme(end-1)
	return duplicateOccurrence{file: file, start: start, end: end, lines: file.blockLines(start, end),
		position: file.position(branchSpan{first.start, last.end}), binding: file.blockBinding(start, end)}
}

func (file *duplicateFile) blockLines(start, end int) int {
	first, last := file.tokenLexeme(start), file.tokenLexeme(end-1)
	a, _ := slices.BinarySearch(file.significant, first.line)
	b, _ := slices.BinarySearch(file.significant, last.lastLine+1)
	return b - a
}

func (file *duplicateFile) minimumBlockSize(start, end, minimum int) int {
	line, _ := slices.BinarySearch(file.significant, file.tokenLexeme(start).line)
	target := file.significant[line+minimum-1]
	last := start + sort.Search(end-start, func(i int) bool { return file.tokenLexeme(start+i).lastLine >= target })
	boundary, _ := slices.BinarySearch(file.statementEnds, last+1)
	if boundary < len(file.statementEnds) {
		end = min(end, file.statementEnds[boundary])
	}
	return end - start
}

func (file *duplicateFile) blockBinding(start, end int) string {
	// Surrounding tokens separate a replacement from a surviving block with identical content.
	var binding string
	if start > 0 {
		binding = file.tokenLexeme(start - 1).value
	}
	if end < file.tokenCount() {
		binding += "\x00" + file.tokenLexeme(end).value
	}
	return binding
}

func (index *duplicateBlockIndex) duplicateMethodPair(a, b duplicateOccurrence) bool {
	left, right := index.methodAt(a), index.methodAt(b)
	return left.methodGroup != nil && left.methodGroup == right.methodGroup &&
		(left.file != right.file || left.start != right.start)
}

func (index *duplicateBlockIndex) methodAt(block duplicateOccurrence) duplicateOccurrence {
	methods := index.methods[block.file]
	i := sort.Search(len(methods), func(i int) bool { return methods[i].start > block.start }) - 1
	for i >= 0 {
		if block.end <= methods[i].end {
			return methods[i].duplicateOccurrence
		}
		i = methods[i].parent
	}
	return duplicateOccurrence{}
}

func duplicateMethodRanges(sources map[*duplicateFile][]duplicateOccurrence) map[*duplicateFile][]duplicateMethodRange {
	result := make(map[*duplicateFile][]duplicateMethodRange, len(sources))
	for file, occurrences := range sources {
		slices.SortFunc(occurrences, func(a, b duplicateOccurrence) int { return cmp.Compare(a.start, b.start) })
		ranges := make([]duplicateMethodRange, 0, len(occurrences))
		for _, occurrence := range occurrences {
			parent := len(ranges) - 1
			for parent >= 0 && ranges[parent].end <= occurrence.start {
				parent = ranges[parent].parent
			}
			ranges = append(ranges, duplicateMethodRange{occurrence, parent})
		}
		result[file] = ranges
	}
	return result
}

func (index *duplicateBlockIndex) indexBase(seeds duplicateSeeds) {
	// Longest matches own overlapping occurrences before shorter matches are reported.
	slices.SortStableFunc(index.groups, func(a, b *duplicateGroup) int {
		return cmp.Compare(b.after[0].end-b.after[0].start, a.after[0].end-a.after[0].start)
	})
	claimed := map[*duplicateFile][]duplicateBlockRegion{}
	accepted := index.groups[:0]
	for _, group := range index.groups {
		if !index.budget.take() {
			break
		}
		example := group.after[0]
		seedSize := min(index.seedSize, example.end-example.start)
		key := example.file.key(example.start, example.start+seedSize, index.powers)
		if !index.collectBase(group, seeds[key]) {
			break
		}
		group.after = index.unclaimedBlockCopies(group.after, claimed)
		if len(group.after) < 2 {
			continue
		}
		accepted = append(accepted, group)
		for _, occurrence := range group.after {
			claimed[occurrence.file] = append(claimed[occurrence.file], duplicateBlockRegion{occurrence.start, occurrence.end})
		}
	}
	index.groups = accepted
}

func (index *duplicateBlockIndex) unclaimedBlockCopies(
	copies []duplicateOccurrence, claimed map[*duplicateFile][]duplicateBlockRegion,
) []duplicateOccurrence {
	slices.SortStableFunc(copies, func(a, b duplicateOccurrence) int {
		return cmp.Or(cmp.Compare(a.file.source.path, b.file.source.path), cmp.Compare(a.start, b.start))
	})
	available := copies[:0]
	var previous duplicateOccurrence
	for _, current := range copies {
		if (previous.file != current.file || previous.end <= current.start) &&
			!current.overlapsClaimedBlock(claimed[current.file], index.budget) {
			available = append(available, current)
			previous = current
		}
	}
	return available
}

func (index *duplicateBlockIndex) collectBase(group *duplicateGroup, hits []duplicateSeed) bool {
	example := group.after[0]
	size := example.end - example.start
	key := example.file.key(example.start, example.end, index.powers)
	for _, seed := range hits {
		if !index.budget.take() {
			return false
		}
		end := seed.start + size
		region := index.containing(seed)
		if end > region.end || seed.file.key(seed.start, end, index.powers) != key ||
			!duplicateBlockStart(seed, region, 0) || !duplicateBlockEnd(seed, region, size) {
			continue
		}
		prior := seed.file.blockOccurrence(seed.start, end)
		if prior.lines >= index.minimum && duplicateEqual(example, prior, index.budget) {
			group.before = append(group.before, prior)
		}
		if index.budget.left < 0 || index.budget.ctx.Err() != nil {
			return false
		}
	}
	return true
}

func (occurrence duplicateOccurrence) overlapsClaimedBlock(
	regions []duplicateBlockRegion, budget *duplicateBudget,
) bool {
	for _, region := range regions {
		if !budget.take() || (occurrence.start < region.end && occurrence.end > region.start) {
			return true
		}
	}
	return false
}
