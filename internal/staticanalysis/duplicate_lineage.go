package staticanalysis

import (
	"cmp"
	"context"
	"slices"
	"sort"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type duplicateCallable struct {
	file       *duplicateFile
	function   *functionMetrics
	start, end int
	parent     int
}

type duplicateCallableMatch struct {
	prior                     *duplicateCallable
	prefix                    int
	uncertain, stopped, limit bool
}

type duplicateFileMatch struct {
	unchanged, limited bool
}

type duplicateLineage struct {
	matches     map[*duplicateCallable]*duplicateCallableMatch
	baseFiles   map[string]*duplicateFile
	fileMatches map[*duplicateFile]duplicateFileMatch
	powers      []uint64
	budget      duplicateBudget
	opaqueBase  bool
}

func (file *duplicateFile) indexDuplicateCallables(ctx context.Context) {
	functions := file.source.metrics.functions
	for i := range functions {
		if ctx.Err() != nil {
			return
		}
		function := &functions[i]
		if !function.duplicateBody.valid() || function.duplicateSynthetic {
			continue
		}
		start, end := file.tokenSpan(function.duplicateBody)
		if start < end {
			file.callables = append(file.callables, duplicateCallable{file: file, function: function, start: start, end: end})
		}
	}
	if len(file.callables) == 0 {
		return
	}
	slices.SortStableFunc(file.callables, func(a, b duplicateCallable) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
	for i := range file.callables {
		parent := i - 1
		for parent >= 0 && file.callables[parent].end <= file.callables[i].start {
			parent = file.callables[parent].parent
		}
		file.callables[i].parent = parent
	}
}

func (o duplicateOccurrence) callable() *duplicateCallable {
	callables := o.file.callables
	i := sort.Search(len(callables), func(i int) bool { return callables[i].start > o.start }) - 1
	for i >= 0 && callables[i].end <= o.start {
		i = callables[i].parent
	}
	if i >= 0 && o.end <= callables[i].end {
		return &callables[i]
	}
	return nil
}

func pairDuplicateCallables(
	ctx context.Context, files [2][]*duplicateFile, changedBase map[string]bool, powers []uint64,
) *duplicateLineage {
	before, after := files[review.Base], files[review.Head]
	lineage := &duplicateLineage{
		matches: map[*duplicateCallable]*duplicateCallableMatch{}, powers: powers,
		baseFiles: make(map[string]*duplicateFile, len(before)), fileMatches: map[*duplicateFile]duplicateFileMatch{},
		budget: duplicateBudget{ctx: ctx, left: maxDuplicateComparisons},
	}
	for _, file := range before {
		lineage.baseFiles[file.source.path] = file
	}
	for path := range changedBase {
		if file := lineage.baseFiles[path]; file == nil || file.literalOnly {
			lineage.opaqueBase = true
			break
		}
	}
	lineage.indexPairs(ctx, before, after)
	return lineage
}

func (lineage *duplicateLineage) indexPairs(ctx context.Context, before, after []*duplicateFile) {
	baseSources, baseCallables := duplicateCallableSources(before)
	headSources, headCallables := duplicateCallableSources(after)
	lineage.indexPredecessors(headSources)
	pairs, err := pairFunctions(ctx, baseSources, headSources)
	if err != nil {
		return
	}
	moved := make(map[*functionMetrics]bool, len(pairs.transferred))
	for _, prior := range pairs.transferred {
		moved[prior] = true
	}
	for i, head := range pairs.after {
		if callable := headCallables[head.function]; callable != nil {
			prior := pairs.matched[i]
			if moved[prior] {
				prior = nil
			}
			if transfer := pairs.transferred[i]; transfer != nil {
				prior = transfer
			}
			lineage.matches[callable] = &duplicateCallableMatch{
				prior: baseCallables[prior], uncertain: head.blocked || pairs.uncertain[i],
			}
		}
	}
}

func (lineage *duplicateLineage) indexPredecessors(head []analyzedSource) {
	for i := range head {
		source := &head[i]
		if !source.report && source.predecessor == "" && lineage.baseFiles[source.path] != nil {
			source.predecessor = source.path
		}
	}
}

func duplicateCallableSources(files []*duplicateFile) ([]analyzedSource, map[*functionMetrics]*duplicateCallable) {
	sources := make([]analyzedSource, 0, len(files))
	callables := map[*functionMetrics]*duplicateCallable{}
	for _, file := range files {
		for i := range file.callables {
			callable := &file.callables[i]
			callables[callable.function] = callable
		}
		sources = append(sources, file.source)
	}
	return sources, callables
}

func (lineage *duplicateLineage) identity(o duplicateOccurrence, id RuleID, pass int, head bool) duplicateIdentity {
	owner := o.callable()
	baseScope := owner
	path := o.file.source.path
	if head && o.file.source.predecessor != "" {
		path = o.file.source.predecessor
	}
	if head && owner != nil {
		match := lineage.matches[owner]
		if match == nil || match.uncertain || match.prior == nil {
			return duplicateIdentity{}
		}
		baseScope = match.prior
	}
	if id == DuplicateMethods {
		if pass == 0 {
			return duplicateIdentity{scope: baseScope}
		}
		return duplicateIdentity{}
	}
	switch pass {
	case 0:
		if baseScope != nil && baseScope.file.source.path != path {
			return duplicateIdentity{}
		}
		line := o.position.StartLine
		if head && o.file.source.predecessor != "" {
			line = projectSymbolLine(o.file.project, line)
		}
		if line > 0 {
			return duplicateIdentity{scope: baseScope, path: path, line: line, column: o.position.StartColumn}
		}
	case 1:
		if owner == nil {
			if !head || lineage.unchangedFile(o.file) {
				return duplicateIdentity{path: path, line: o.start + 1}
			}
		} else {
			offset := o.start - owner.start
			if !head || id == DuplicateCodeBlocks && lineage.matchPrefix(owner, offset) ||
				id == DuplicateStringLiterals && lineage.unchangedBody(owner) {
				return duplicateIdentity{scope: baseScope, line: offset + 1}
			}
		}
	case 2:
		if o.binding != "" {
			if baseScope != nil {
				path = ""
			}
			return duplicateIdentity{scope: baseScope, path: path, binding: o.binding}
		}
	}
	return duplicateIdentity{}
}

func (lineage *duplicateLineage) unchangedFile(file *duplicateFile) bool {
	if match, exists := lineage.fileMatches[file]; exists {
		return match.unchanged
	}
	prior := lineage.baseFiles[file.source.predecessor]
	match := duplicateFileMatch{}
	// Comment edits can break the diff's row correspondence without changing any token.
	if prior != nil && !file.literalOnly && !prior.literalOnly {
		head := duplicateOccurrence{file: file, end: file.tokenCount()}
		base := duplicateOccurrence{file: prior, end: prior.tokenCount()}
		match.unchanged = lineage.compatibleTokens(head, base) && duplicateEqual(head, base, &lineage.budget)
		match.limited = lineage.budget.left < 0
	}
	lineage.fileMatches[file] = match
	return match.unchanged
}

func (lineage *duplicateLineage) unchangedBody(owner *duplicateCallable) bool {
	match := lineage.matches[owner]
	if match == nil || match.prior == nil {
		return false
	}
	prior := match.prior
	return owner.function.duplicateShape == prior.function.duplicateShape &&
		lineage.compatibleTokens(duplicateOccurrence{file: owner.file, start: owner.start, end: owner.end},
			duplicateOccurrence{file: prior.file, start: prior.start, end: prior.end}) &&
		lineage.matchPrefix(owner, owner.end-owner.start)
}

func (lineage *duplicateLineage) compatibleTokens(a, b duplicateOccurrence) bool {
	if a.end-a.start != b.end-b.start {
		return false
	}
	return a.file.prefix == nil || b.file.prefix == nil ||
		a.file.key(a.start, a.end, lineage.powers) == b.file.key(b.start, b.end, lineage.powers)
}

func (lineage *duplicateLineage) matchPrefix(owner *duplicateCallable, end int) bool {
	match := lineage.matches[owner]
	if match == nil || match.prior == nil || end > match.prior.end-match.prior.start {
		return false
	}
	prior := match.prior
	// The same callable and equal prefix anchor a block even after edits farther down the body.
	for match.prefix < end && !match.stopped {
		if !lineage.budget.take() {
			match.stopped, match.limit = true, true
			break
		}
		headToken := owner.file.tokenLexeme(owner.start + match.prefix)
		baseToken := prior.file.tokenLexeme(prior.start + match.prefix)
		if !duplicateTokensEqual(headToken, baseToken) {
			match.stopped = true
			break
		}
		match.prefix++
	}
	return match.prefix >= end
}

func (lineage *duplicateLineage) unverifiable(o duplicateOccurrence) bool {
	owner := o.callable()
	if o.file.literalOnly || owner == nil && lineage.fileMatches[o.file].limited {
		return true
	}
	match := lineage.matches[owner]
	if match != nil && (match.uncertain || match.limit) {
		return true
	}
	if !lineage.opaqueBase {
		return false
	}
	// A complete predecessor for the same callable can still prove a new occurrence.
	return match == nil || match.prior == nil || match.prior.file.source.path != o.file.source.predecessor
}
