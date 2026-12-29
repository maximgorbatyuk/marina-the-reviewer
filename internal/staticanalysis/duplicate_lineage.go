package staticanalysis

import (
	"cmp"
	"context"
	"slices"
)

type duplicateCallable struct {
	file       *duplicateFile
	function   *functionMetrics
	start, end int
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
			file.callables = append(file.callables, duplicateCallable{file, function, start, end})
		}
	}
	if len(file.callables) == 0 {
		return
	}
	slices.SortStableFunc(file.callables, func(a, b duplicateCallable) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
	file.owners = make([]int, len(file.tokens))
	var open []int
	next := 0
	for i := range file.tokens {
		if ctx.Err() != nil {
			return
		}
		for len(open) != 0 && file.callables[open[len(open)-1]].end <= i {
			open = open[:len(open)-1]
		}
		for next < len(file.callables) && file.callables[next].start == i {
			open = append(open, next)
			next++
		}
		if len(open) != 0 {
			file.owners[i] = open[len(open)-1] + 1
		}
	}
}

func (o duplicateOccurrence) callable() *duplicateCallable {
	if o.start >= len(o.file.owners) || o.file.owners[o.start] == 0 {
		return nil
	}
	owner := &o.file.callables[o.file.owners[o.start]-1]
	if o.end <= owner.end {
		return owner
	}
	return nil
}

func pairDuplicateCallables(ctx context.Context, before, after []*duplicateFile, changedBase map[string]bool, powers []uint64) *duplicateLineage {
	lineage := &duplicateLineage{
		matches: map[*duplicateCallable]*duplicateCallableMatch{}, powers: powers,
		baseFiles: make(map[string]*duplicateFile, len(before)), fileMatches: map[*duplicateFile]duplicateFileMatch{},
		budget: duplicateBudget{ctx: ctx, left: maxDuplicateComparisons},
	}
	baseSources, baseCallables := duplicateCallableSources(before)
	headSources, headCallables := duplicateCallableSources(after)
	for _, file := range before {
		lineage.baseFiles[file.source.path] = file
	}
	for path := range changedBase {
		if lineage.baseFiles[path] == nil {
			lineage.opaqueBase = true
			break
		}
	}
	for i := range headSources {
		source := &headSources[i]
		if !source.report && source.predecessor == "" && lineage.baseFiles[source.path] != nil {
			source.predecessor = source.path
		}
	}
	pairs, err := pairFunctions(ctx, baseSources, headSources)
	if err != nil {
		return lineage
	}
	for i, head := range pairs.after {
		if callable := headCallables[head.function]; callable != nil {
			prior := baseCallables[pairs.matched[i]]
			lineage.matches[callable] = &duplicateCallableMatch{prior: prior, uncertain: head.blocked || pairs.uncertain[i]}
		}
	}
	return lineage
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
	if prior != nil && file.key(0, len(file.tokens), lineage.powers) == prior.key(0, len(prior.tokens), lineage.powers) {
		head := duplicateOccurrence{file: file, end: len(file.tokens)}
		base := duplicateOccurrence{file: prior, end: len(prior.tokens)}
		match.unchanged = duplicateEqual(head, base, &lineage.budget)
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
		owner.file.key(owner.start, owner.end, lineage.powers) == prior.file.key(prior.start, prior.end, lineage.powers) &&
		lineage.matchPrefix(owner, owner.end-owner.start)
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
		if !duplicateTokensEqual(owner.file.tokens[owner.start+match.prefix], prior.file.tokens[prior.start+match.prefix]) {
			match.stopped = true
			break
		}
		match.prefix++
	}
	return match.prefix >= end
}

func (lineage *duplicateLineage) unverifiable(o duplicateOccurrence) bool {
	owner := o.callable()
	if owner == nil && lineage.fileMatches[o.file].limited {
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
