package staticanalysis

import (
	"cmp"
	"slices"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func (index *duplicateBlockIndex) scan(files []*duplicateFile, revision review.Revision, keys map[duplicateKey]bool) duplicateSeeds {
	seeds := duplicateSeeds{}
	for _, file := range files {
		if !index.budget.take() {
			return seeds
		}
		regions := file.duplicateRegions()
		index.regions[file] = regions
		for _, region := range regions {
			if file.blockLines(region.start, region.end) < index.minimum {
				continue
			}
			if !index.scanRegion(seeds, file, region, revision, keys) {
				return seeds
			}
		}
	}
	return seeds
}

func (index *duplicateBlockIndex) scanRegion(
	seeds duplicateSeeds, file *duplicateFile, region duplicateBlockRegion, revision review.Revision, keys map[duplicateKey]bool,
) bool {
	next, _ := slices.BinarySearch(file.blockStarts, region.start+1)
	for start := region.start; start < region.end; {
		if !index.budget.take() {
			return false
		}
		seed := duplicateSeed{file: file, start: start}
		if start+index.seedSize <= region.end && index.minimum <= file.blockLines(start, region.end) {
			if revision == review.Head {
				seed.required = max(index.seedSize, file.minimumBlockSize(start, region.end, index.minimum))
			}
			index.addWantedSeed(seeds, seed, index.seedSize, keys)
		}
		if !index.scanShortSeeds(seeds, seed, region, keys) {
			return false
		}
		if next == len(file.blockStarts) {
			break
		}
		start = file.blockStarts[next]
		next++
	}
	return true
}

func (index *duplicateBlockIndex) scanShortSeeds(
	seeds duplicateSeeds, seed duplicateSeed, region duplicateBlockRegion, keys map[duplicateKey]bool,
) bool {
	// Short matches can meet the line minimum with sparse syntax or multiline tokens.
	end := min(seed.start+index.seedSize-1, region.end)
	if end <= seed.start || seed.file.blockLines(seed.start, end) < index.minimum {
		return true
	}
	for size := 1; seed.start+size <= end; size++ {
		if !index.budget.take() {
			return false
		}
		if duplicateBlockEnd(seed, region, size) && seed.file.blockLines(seed.start, seed.start+size) >= index.minimum {
			index.addWantedSeed(seeds, duplicateSeed{file: seed.file, start: seed.start, required: size}, size, keys)
		}
	}
	return true
}

func (index *duplicateBlockIndex) addSeed(seeds duplicateSeeds, seed duplicateSeed, size int) {
	index.addWantedSeed(seeds, seed, size, nil)
}

func (index *duplicateBlockIndex) addWantedSeed(seeds duplicateSeeds, seed duplicateSeed, size int, keys map[duplicateKey]bool) {
	key := seed.file.key(seed.start, seed.start+size, index.powers)
	if keys == nil || keys[key] {
		seeds[key] = append(seeds[key], seed)
	}
}

func (index *duplicateBlockIndex) compareHead(seeds duplicateSeeds) {
	keys := make([]duplicateKey, 0, len(seeds))
	for key, hits := range seeds {
		if len(hits) >= 2 {
			keys = append(keys, key)
		}
	}
	// Compare uncommon keys first so a frequent prefix cannot starve unrelated copies.
	slices.SortFunc(keys, func(a, b duplicateKey) int {
		return cmp.Or(
			cmp.Compare(len(seeds[a]), len(seeds[b])),
			cmp.Compare(a.hash, b.hash),
			cmp.Compare(a.tokens, b.tokens),
		)
	})
	index.compareWithin(index.budget.left, func() {
		for _, key := range keys {
			if index.budget.left <= 0 || index.budget.ctx.Err() != nil || len(index.groups) >= maxDuplicateBlockGroups {
				index.limited = true
				return
			}
			hits := seeds[key]
			if len(hits) <= maxDuplicateSeedHits {
				index.compareRequiredPairs(hits, key.tokens, 0)
				continue
			}
			index.compareWithin(maxDuplicateSeedWork, func() { index.comparePopularSeeds(hits, key.tokens) })
		}
	})
}

func (index *duplicateBlockIndex) compareWithin(limit int, compare func()) {
	overall := index.budget
	limit = min(overall.left, limit)
	if limit < 0 {
		return
	}
	index.budget = &duplicateBudget{ctx: overall.ctx, left: limit}
	compare()
	index.limited = index.limited || index.budget.left < 0
	overall.left -= limit - max(0, index.budget.left)
	index.budget = overall
}

func (index *duplicateBlockIndex) comparePopularSeeds(hits []duplicateSeed, size int) {
	lengths := make([]int, 0, len(hits))
	for _, seed := range hits {
		lengths = append(lengths, seed.required)
	}
	slices.Sort(lengths)
	lengths = slices.Compact(lengths)
	for _, required := range lengths {
		seeds, found := index.qualifyingSeeds(hits, required)
		if !found {
			return
		}
		index.compareQualifyingSeeds(seeds, size, required)
	}
}

// An exact block must reach the minimum line count at both locations.
func (index *duplicateBlockIndex) qualifyingSeeds(hits []duplicateSeed, required int) (duplicateSeeds, bool) {
	seeds := duplicateSeeds{}
	for _, seed := range hits {
		if !index.budget.take() {
			return nil, false
		}
		if seed.required <= required && seed.start+required <= index.containing(seed).end {
			index.addSeed(seeds, seed, required)
		}
	}
	return seeds, true
}

func (index *duplicateBlockIndex) compareQualifyingSeeds(seeds duplicateSeeds, size, required int) {
	keys := make([]duplicateKey, 0, len(seeds))
	for key, hits := range seeds {
		if len(hits) >= 2 {
			keys = append(keys, key)
		}
	}
	slices.SortFunc(keys, func(a, b duplicateKey) int {
		return cmp.Or(cmp.Compare(len(seeds[a]), len(seeds[b])), cmp.Compare(a.hash, b.hash))
	})
	for _, key := range keys {
		index.compareRequiredPairs(seeds[key], size, required)
		if index.budget.left < 0 {
			return
		}
	}
}

func (index *duplicateBlockIndex) compareRequiredPairs(hits []duplicateSeed, size, required int) {
	earlier := hits[:0]
	for _, seed := range hits {
		region := index.containing(seed)
		for _, previous := range earlier {
			if !index.budget.take() || len(index.groups) >= maxDuplicateBlockGroups {
				index.limited = true
				return
			}
			// The longer qualifying prefix determines which pass owns the pair.
			if required == 0 || required == max(seed.required, previous.required) {
				index.compare(previous, seed, region, size)
			}
		}
		if denseSeedRun(earlier, seed, region, size) {
			index.limited = true
			earlier[len(earlier)-1] = seed
		} else {
			earlier = append(earlier, seed)
		}
	}
}

func denseSeedRun(hits []duplicateSeed, current duplicateSeed, region duplicateBlockRegion, size int) bool {
	if len(hits) < maxDuplicateSeedHits {
		return false
	}
	first := hits[len(hits)-maxDuplicateSeedHits]
	return first.file == current.file && first.start >= region.start &&
		current.start-first.start < maxDuplicateSeedHits*size
}
