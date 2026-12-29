package staticanalysis

import (
	"cmp"
	"slices"
	"sort"
)

const (
	duplicateSeedTokens     = 8
	maxDuplicateSeedHits    = 8
	maxDuplicateBlockGroups = 8192
	maxDuplicateAlignments  = 1 << 16
)

type duplicateSeed struct {
	file  *duplicateFile
	start int
}

type duplicateSeedList struct {
	hits    []duplicateSeed
	limited bool
}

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
	seen              map[duplicateBlockAlignment]int
	spans             map[duplicateBlockSpan]bool
	limited           bool
}

type duplicateBlockSpan struct {
	group      *duplicateGroup
	file       *duplicateFile
	start, end int
}

func duplicateBlocks(before, after []*duplicateFile, powers []uint64, methods map[*duplicateFile][]duplicateOccurrence, minimum int, budget *duplicateBudget) ([]*duplicateGroup, bool) {
	index := duplicateBlockIndex{
		powers: powers, budget: budget, minimum: minimum, seedSize: min(duplicateSeedTokens, minimum),
		regions: map[*duplicateFile][]duplicateBlockRegion{}, methods: duplicateMethodRanges(methods), byKey: map[duplicateKey][]*duplicateGroup{},
		seen: map[duplicateBlockAlignment]int{}, spans: map[duplicateBlockSpan]bool{},
	}
	base := index.scan(before, false)
	index.scan(after, true)
	index.indexBase(base)
	return index.groups, index.limited || budget.left < 0
}

func (index *duplicateBlockIndex) scan(files []*duplicateFile, head bool) map[duplicateKey]duplicateSeedList {
	seeds := map[duplicateKey]duplicateSeedList{}
	for _, file := range files {
		if !index.budget.take() {
			return seeds
		}
		regions := file.duplicateRegions()
		index.regions[file] = regions
		for _, region := range regions {
			if !index.scanRegion(seeds, file, region, head) {
				return seeds
			}
		}
	}
	return seeds
}

func (index *duplicateBlockIndex) scanRegion(seeds map[duplicateKey]duplicateSeedList, file *duplicateFile, region duplicateBlockRegion, head bool) bool {
	for start := region.start; start < region.end; start++ {
		if !index.budget.take() {
			return false
		}
		seed := duplicateSeed{file, start}
		end := min(start+index.seedSize, region.end)
		if end-start == index.seedSize && !index.addSeed(seeds, seed, region, index.seedSize, head) {
			return false
		}
		// A multiline token can meet the line minimum before the usual window fills.
		if end-start < index.seedSize || file.tokens[end-1].lastLine-file.tokens[start].line+1 >= index.minimum {
			if !index.scanShortSeeds(seeds, seed, region, head) {
				return false
			}
		}
	}
	return true
}

func (index *duplicateBlockIndex) scanShortSeeds(seeds map[duplicateKey]duplicateSeedList, seed duplicateSeed, region duplicateBlockRegion, head bool) bool {
	if !duplicateBlockStart(seed, region, 0) {
		return true
	}
	for size := 1; size < index.seedSize && seed.start+size <= region.end; size++ {
		if duplicateBlockEnd(seed, region, size) && seed.file.blockLines(seed.start, seed.start+size) >= index.minimum {
			if !index.addSeed(seeds, seed, region, size, head) {
				return false
			}
		}
	}
	return true
}

func (index *duplicateBlockIndex) addSeed(seeds map[duplicateKey]duplicateSeedList, seed duplicateSeed, region duplicateBlockRegion, size int, head bool) bool {
	key := seed.file.key(seed.start, seed.start+size, index.powers)
	list := seeds[key]
	if head {
		for _, earlier := range list.hits {
			if !index.budget.take() || len(index.groups) >= maxDuplicateBlockGroups {
				index.limited = true
				return false
			}
			index.compare(earlier, seed, region, size)
		}
	}
	if len(list.hits) < maxDuplicateSeedHits {
		list.hits = append(list.hits, seed)
	} else {
		list.limited = true
		index.limited = true
		// Keep early representatives and the most recent candidate.
		list.hits[len(list.hits)-1] = seed
	}
	seeds[key] = list
	return true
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
	slices.SortFunc(bodies, func(a, b duplicateBlockRegion) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
	cuts := []int{0, len(file.tokens)}
	outerEnd := 0
	for _, body := range bodies {
		start, end := body.start, body.end
		if start < outerEnd {
			continue
		}
		// A nested callable is part of its enclosing declaration's token sequence.
		outerEnd = end
		if start < end && file.tokens[start].value == "{" {
			start++
		}
		if end > start && file.tokens[end-1].value == "}" {
			end--
		}
		cuts = append(cuts, start, end)
	}
	slices.Sort(cuts)
	cuts = slices.Compact(cuts)
	regions := make([]duplicateBlockRegion, 0, len(cuts)-1)
	for i := 1; i < len(cuts); i++ {
		regions = append(regions, duplicateBlockRegion{cuts[i-1], cuts[i]})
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
	limit := index.seen[alignment]
	if limit > right.start {
		return
	}
	sameFile := left.file == right.file
	if sameFile && right.start-left.start < seedSize {
		return
	}
	leftRegion := index.containing(left)
	low, high := 0, 0
	for high = 0; high < seedSize; high++ {
		if !index.sameToken(left, right, high) {
			return
		}
	}
	maximum := min(leftRegion.end-left.start, rightRegion.end-right.start)
	if sameFile {
		maximum = min(maximum, right.start-left.start)
	}
	for high < maximum && index.sameToken(left, right, high) {
		high++
	}
	minimum := max(leftRegion.start-left.start, rightRegion.start-right.start)
	if sameFile {
		minimum = max(minimum, high-(right.start-left.start))
	}
	for low > minimum && index.sameToken(left, right, low-1) {
		low--
	}
	if limit != 0 || len(index.seen) < maxDuplicateAlignments {
		index.seen[alignment] = right.start + high
	} else {
		index.limited = true
	}
	for low < high && (!duplicateBlockStart(left, leftRegion, low) || !duplicateBlockStart(right, rightRegion, low)) {
		low++
	}
	for high > low && (!duplicateBlockEnd(left, leftRegion, high) || !duplicateBlockEnd(right, rightRegion, high)) {
		high--
	}
	if low == high {
		return
	}
	a := left.file.blockOccurrence(left.start+low, left.start+high)
	b := right.file.blockOccurrence(right.start+low, right.start+high)
	if a.lines < index.minimum || b.lines < index.minimum || index.duplicateMethodPair(a, b) {
		return
	}
	key := a.file.key(a.start, a.end, index.powers)
	group := duplicateTokenGroup(index.byKey[key], a, index.budget)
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
	return index.budget.take() && duplicateTokensEqual(a.file.tokens[a.start+offset], b.file.tokens[b.start+offset])
}

func duplicateBlockStart(seed duplicateSeed, region duplicateBlockRegion, offset int) bool {
	i := seed.start + offset
	return i == region.start || duplicateStatementEnd(seed.file.tokens[i-1]) || seed.file.tokens[i-1].value == "{"
}

func duplicateBlockEnd(seed duplicateSeed, region duplicateBlockRegion, offset int) bool {
	i := seed.start + offset
	return i == region.end || duplicateStatementEnd(seed.file.tokens[i-1])
}

func duplicateStatementEnd(token duplicateToken) bool {
	return token.endStatement || token.value == ";" || token.value == "}"
}

func (file *duplicateFile) blockOccurrence(start, end int) duplicateOccurrence {
	first, last := file.tokens[start], file.tokens[end-1]
	return duplicateOccurrence{file: file, start: start, end: end, lines: file.blockLines(start, end),
		position: file.position(branchSpan{first.start, last.end}), binding: file.blockBinding(start, end)}
}

func (file *duplicateFile) blockLines(start, end int) int {
	first, last := file.tokens[start], file.tokens[end-1]
	a, _ := slices.BinarySearch(file.significant, first.line)
	b, _ := slices.BinarySearch(file.significant, last.lastLine+1)
	return b - a
}

func (file *duplicateFile) blockBinding(start, end int) string {
	// Surrounding tokens separate a replacement from a surviving block with identical content.
	var binding string
	if start > 0 {
		binding = file.tokens[start-1].value
	}
	if end < len(file.tokens) {
		binding += "\x00" + file.tokens[end].value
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

func (index *duplicateBlockIndex) indexBase(seeds map[duplicateKey]duplicateSeedList) {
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
		list := seeds[key]
		if list.limited {
			index.limited = true
			continue
		}
		for _, seed := range list.hits {
			end := seed.start + example.end - example.start
			region := index.containing(seed)
			if end > region.end || !duplicateBlockStart(seed, region, 0) || !duplicateBlockEnd(seed, region, end-seed.start) {
				continue
			}
			prior := seed.file.blockOccurrence(seed.start, end)
			if prior.lines >= index.minimum && duplicateEqual(example, prior, index.budget) {
				group.before = append(group.before, prior)
			}
		}
		slices.SortStableFunc(group.after, func(a, b duplicateOccurrence) int {
			if file := cmp.Compare(a.file.source.path, b.file.source.path); file != 0 {
				return file
			}
			return cmp.Compare(a.start, b.start)
		})
		available := group.after[:0]
		var previous duplicateOccurrence
		for _, current := range group.after {
			if (previous.file != current.file || previous.end <= current.start) && !index.blockClaimed(claimed, current) {
				available = append(available, current)
				previous = current
			}
		}
		group.after = available
		if len(available) < 2 {
			continue
		}
		accepted = append(accepted, group)
		for _, occurrence := range available {
			claimed[occurrence.file] = append(claimed[occurrence.file], duplicateBlockRegion{occurrence.start, occurrence.end})
		}
	}
	index.groups = accepted
}

func (index *duplicateBlockIndex) blockClaimed(claimed map[*duplicateFile][]duplicateBlockRegion, occurrence duplicateOccurrence) bool {
	for _, span := range claimed[occurrence.file] {
		if !index.budget.take() || (occurrence.start < span.end && occurrence.end > span.start) {
			return true
		}
	}
	return false
}
