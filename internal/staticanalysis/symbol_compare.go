package staticanalysis

import (
	"cmp"
	"context"
	"math"
	"path"
	"sort"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

type analyzedSource struct {
	path            string
	predecessor     string
	baseUnavailable bool
	report          bool
	language        Language
	hunks           []review.Hunk
	metrics         sourceMetrics
}

type functionMatch struct {
	file        string
	function    functionMetrics
	before      *functionMetrics
	beforePath  string
	ambiguous   bool
	branchLines []symbolLineBand
}

type functionRef struct {
	file      *analyzedSource
	function  *functionMetrics
	pairPath  string
	blocked   bool
	baseLine  int
	enclosing int
}

type symbolMatchKey struct {
	scope, pkg, owner, name, parent, signature, body string
	line, column                                     int
	closure                                          bool
}

type symbolKeyFunc func(functionRef) (symbolMatchKey, bool)

type symbolMatchIndex struct {
	index, count int
}

type symbolPairing struct {
	before, after []functionRef
	used          []bool
	matched       []*functionMetrics
	uncertain     []bool
}

func pairFunctions(ctx context.Context, base, head []analyzedSource) (symbolPairing, error) {
	if err := ctx.Err(); err != nil {
		return symbolPairing{}, err
	}
	basePaths, unknownHead := make(map[string]bool, len(base)), map[string]bool{}
	for _, file := range base {
		if err := ctx.Err(); err != nil {
			return symbolPairing{}, err
		}
		basePaths[file.path] = file.metrics.complete
	}
	for _, file := range head {
		if err := ctx.Err(); err != nil {
			return symbolPairing{}, err
		}
		if file.predecessor != "" && (!file.metrics.complete || file.baseUnavailable) {
			unknownHead[file.predecessor] = true
		}
	}
	before := functionRefs(ctx, base, basePaths, unknownHead, false)
	after := functionRefs(ctx, head, basePaths, unknownHead, true)
	pairs := symbolPairing{before: before, after: after, used: make([]bool, len(before)),
		matched: make([]*functionMetrics, len(after)), uncertain: make([]bool, len(after))}
	// Consume surviving declarations before testing whether an identical body moved or was copied.
	pairs.match(ctx, unchangedSymbolPosition, false)
	pairs.matchClosurePermutations(ctx)
	for _, pass := range []struct {
		key              symbolKeyFunc
		countBlockedHead bool
	}{
		{key: pinnedClosurePosition}, {key: pinnedBody}, {key: pinnedSignature}, {key: pinnedName},
		// An unavailable Base can still leave competing evidence in the Head package.
		{key: packageSymbolSignature, countBlockedHead: true},
		{key: pinnedRenamedBody}, {key: globalNamedBody}, {key: globalSymbolBody}, {key: transferredTypeMember},
	} {
		pairs.match(ctx, pass.key, pass.countBlockedHead)
		if err := ctx.Err(); err != nil {
			return symbolPairing{}, err
		}
	}
	for _, key := range []symbolKeyFunc{pinnedSignature, packageSymbolName, globalSymbolBody, transferredTypeMember, pinnedClosureWithoutParent} {
		pairs.markUncertain(ctx, key)
		if err := ctx.Err(); err != nil {
			return symbolPairing{}, err
		}
	}
	pairs.markClosuresInEditedParents(ctx)
	return pairs, ctx.Err()
}

func matchFunctions(ctx context.Context, base, head []analyzedSource) ([]functionMatch, error) {
	pairs, err := pairFunctions(ctx, base, head)
	if err != nil {
		return nil, err
	}
	var matches []functionMatch
	var priorPaths map[*functionMetrics]string
	branchMaps := map[string][]symbolLineBand{}
	for i, ref := range pairs.after {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if ref.file.report {
			match := functionMatch{file: ref.file.path, function: *ref.function, before: pairs.matched[i], ambiguous: ref.blocked || pairs.uncertain[i]}
			if !match.ambiguous && match.before != nil {
				if priorPaths == nil {
					priorPaths = make(map[*functionMetrics]string, len(pairs.before))
					for _, prior := range pairs.before {
						priorPaths[prior.function] = prior.file.path
					}
				}
				match.beforePath = priorPaths[match.before]
				if ref.file.predecessor == match.beforePath && len(ref.function.branchIssues) != 0 && len(match.before.branchIssues) != 0 {
					positions, exists := branchMaps[ref.file.path]
					if !exists {
						positions = symbolLineMap(ctx, ref.file.hunks, false)
						branchMaps[ref.file.path] = positions
					}
					match.branchLines = positions
				}
			}
			matches = append(matches, match)
		}
	}
	return matches, nil
}

func (p *symbolPairing) markClosuresInEditedParents(ctx context.Context) {
	type closureKey struct {
		enclosing              *functionMetrics
		owner, name, signature string
	}
	candidates := map[closureKey][]int{}
	for i, ref := range p.after {
		if ctx.Err() != nil {
			return
		}
		f := ref.function
		if ref.blocked || ref.enclosing == -1 || !f.closure || p.matched[i] != nil || p.uncertain[i] {
			continue
		}
		parent := p.matched[ref.enclosing]
		if parent != nil && parent.signature != p.after[ref.enclosing].function.signature {
			key := closureKey{parent, f.owner, f.name, f.signature}
			candidates[key] = append(candidates[key], i)
		}
	}
	if len(candidates) == 0 {
		return
	}
	for i, ref := range p.before {
		if ctx.Err() != nil {
			return
		}
		f := ref.function
		if ref.blocked || ref.enclosing == -1 || !f.closure || p.used[i] {
			continue
		}
		key := closureKey{p.before[ref.enclosing].function, f.owner, f.name, f.signature}
		for _, candidate := range candidates[key] {
			p.uncertain[candidate] = true
		}
		delete(candidates, key)
		if len(candidates) == 0 {
			return
		}
	}
}

func (p *symbolPairing) matchClosurePermutations(ctx context.Context) {
	oldPositions := p.oldIndex(ctx, pinnedClosurePosition)
	if len(oldPositions) < 2 {
		return
	}
	oldBodies := p.oldIndex(ctx, pinnedClosureBody)
	headPositions, headBodies := map[symbolMatchKey]symbolMatchIndex{}, map[symbolMatchKey]symbolMatchIndex{}
	for i, ref := range p.after {
		if ctx.Err() != nil {
			return
		}
		if p.matched[i] != nil || ref.blocked {
			continue
		}
		if position, ok := pinnedClosurePosition(ref); ok {
			addSymbolMatchIndex(headPositions, position, i)
		}
		if body, ok := pinnedClosureBody(ref); ok {
			addSymbolMatchIndex(headBodies, body, i)
		}
	}
	type movedClosure struct{ before, after int }
	edges := map[int]movedClosure{}
	incoming := map[int]bool{}
	for key, head := range headBodies {
		if ctx.Err() != nil {
			return
		}
		body := oldBodies[key]
		position, _ := pinnedClosurePosition(p.after[head.index])
		atPosition := oldPositions[position]
		if head.count != 1 || body.count != 1 || atPosition.count != 1 || headPositions[position].count != 1 ||
			body.index == atPosition.index || p.before[body.index].blocked || p.before[atPosition.index].blocked {
			continue
		}
		edges[atPosition.index] = movedClosure{body.index, head.index}
		incoming[body.index] = true
	}
	// Only a closed permutation proves which bodies moved between occupied positions.
	for start := range edges {
		if incoming[start] {
			continue
		}
		for next, found := edges[start]; found; next, found = edges[start] {
			if ctx.Err() != nil {
				return
			}
			p.uncertain[next.after] = true
			original, _ := pinnedClosurePosition(p.before[next.before])
			if head := headPositions[original]; head.count == 1 {
				p.uncertain[head.index] = true
			}
			delete(edges, start)
			start = next.before
		}
	}
	for _, moved := range edges {
		if ctx.Err() != nil {
			return
		}
		p.matched[moved.after], p.used[moved.before] = p.before[moved.before].function, true
	}
}

func functionRefs(ctx context.Context, files []analyzedSource, basePaths, unknownHead map[string]bool, head bool) []functionRef {
	var refs []functionRef
	for i := range files {
		if ctx.Err() != nil {
			return nil
		}
		file := &files[i]
		if !file.metrics.complete {
			continue
		}
		pairPath, blocked := file.path, unknownHead[file.path]
		if head {
			pairPath = file.predecessor
			blocked = file.baseUnavailable || pairPath != "" && !basePaths[pairPath]
		}
		var lineMap []symbolLineBand
		if head && pairPath != "" && file.language != Go && file.language != "" {
			lineMap = symbolLineMap(ctx, file.hunks, true)
		}
		trackEnclosing := file.language == Java || file.language == CSharp
		var enclosing []int
		for j := range file.metrics.functions {
			if ctx.Err() != nil {
				return nil
			}
			function := &file.metrics.functions[j]
			baseLine := function.position.StartLine
			if lineMap != nil {
				baseLine = projectSymbolLine(lineMap, baseLine)
			}
			parent := -1
			if trackEnclosing {
				// Java and C# collect their explicit functions in lexical preorder.
				for len(enclosing) > 0 {
					top := enclosing[len(enclosing)-1]
					if enclosesFunction(refs[top].function.position, function.position) {
						parent = top
						break
					}
					enclosing = enclosing[:len(enclosing)-1]
				}
				enclosing = append(enclosing, len(refs))
			}
			refs = append(refs, functionRef{file, function, pairPath, blocked, baseLine, parent})
		}
	}
	return refs
}

func enclosesFunction(outer, inner Range) bool {
	start := cmp.Or(cmp.Compare(outer.StartLine, inner.StartLine), cmp.Compare(outer.StartColumn, inner.StartColumn))
	end := cmp.Or(cmp.Compare(outer.EndLine, inner.EndLine), cmp.Compare(outer.EndColumn, inner.EndColumn))
	return start < 0 && end >= 0
}

func (p *symbolPairing) match(ctx context.Context, key symbolKeyFunc, countBlockedHead bool) {
	baseIndex := p.oldIndex(ctx, key)
	headIndex := make(map[symbolMatchKey]symbolMatchIndex)
	for i, ref := range p.after {
		if ctx.Err() != nil {
			return
		}
		if p.matched[i] != nil || (ref.blocked && !countBlockedHead) {
			continue
		}
		if k, ok := key(ref); ok && baseIndex[k].count != 0 {
			addSymbolMatchIndex(headIndex, k, i)
		}
	}
	for k, after := range headIndex {
		if ctx.Err() != nil {
			return
		}
		before := baseIndex[k]
		if before.count == 1 && after.count == 1 && !p.before[before.index].blocked && !p.after[after.index].blocked {
			p.matched[after.index] = p.before[before.index].function
			p.used[before.index] = true
		}
	}
}

func (p *symbolPairing) markUncertain(ctx context.Context, key symbolKeyFunc) {
	baseIndex := p.oldIndex(ctx, key)
	for i, ref := range p.after {
		if ctx.Err() != nil {
			return
		}
		if p.matched[i] != nil || ref.blocked {
			continue
		}
		if k, ok := key(ref); ok && baseIndex[k].count != 0 {
			p.uncertain[i] = true
		}
	}
}

func (p *symbolPairing) oldIndex(ctx context.Context, key symbolKeyFunc) map[symbolMatchKey]symbolMatchIndex {
	index := make(map[symbolMatchKey]symbolMatchIndex)
	for i, ref := range p.before {
		if ctx.Err() != nil {
			return nil
		}
		if p.used[i] {
			continue
		}
		if k, ok := key(ref); ok {
			addSymbolMatchIndex(index, k, i)
		}
	}
	return index
}

func addSymbolMatchIndex(index map[symbolMatchKey]symbolMatchIndex, key symbolMatchKey, at int) {
	index[key] = symbolMatchIndex{at, index[key].count + 1}
}

func pinnedSignature(ref functionRef) (symbolMatchKey, bool) {
	f := ref.function
	return symbolMatchKey{scope: ref.pairPath, pkg: ref.file.metrics.packageName, owner: f.owner,
		name: f.name, parent: f.parent, signature: f.signature, closure: f.closure}, ref.pairPath != ""
}

func pinnedName(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedSignature(ref)
	key.signature = ""
	if ref.file.language == Go || ref.file.language == "" {
		return key, ok && !key.closure && key.name != "init" && key.name != "_"
	}
	// A changed overload also needs a corresponding declaration line in the pinned diff.
	key.line = ref.baseLine
	return key, ok && !key.closure && key.line > 0
}

type symbolLineBand struct {
	headStart, headEnd, baseStart int
}

func symbolLineMap(ctx context.Context, hunks []review.Hunk, includeReplacements bool) []symbolLineBand {
	var bands []symbolLineBand
	base, head := 1, 1
	add := func(start, end, previous int) {
		if start < end {
			bands = append(bands, symbolLineBand{start, end, previous})
		}
	}
	for _, hunk := range hunks {
		startBase := hunkTextOffset(hunk.OldStart, hunk.OldCount) + 1
		startHead := hunkTextOffset(hunk.NewStart, hunk.NewCount) + 1
		add(head, startHead, base)
		base, head = startBase, startHead
		oldStart, newStart := base, head
		for _, line := range hunk.Lines {
			if ctx.Err() != nil {
				return nil
			}
			if line == "" {
				continue
			}
			switch line[0] {
			case '-':
				base++
			case '+':
				head++
			case ' ':
				if includeReplacements {
					add(newStart, newStart+min(base-oldStart, head-newStart), oldStart)
				}
				add(head, head+1, base)
				base, head = base+1, head+1
				oldStart, newStart = base, head
			}
		}
		if includeReplacements {
			add(newStart, newStart+min(base-oldStart, head-newStart), oldStart)
		}
	}
	add(head, math.MaxInt, base)
	return bands
}

func projectSymbolLine(bands []symbolLineBand, line int) int {
	i := sort.Search(len(bands), func(i int) bool { return bands[i].headEnd > line })
	if i == len(bands) || line < bands[i].headStart {
		return 0
	}
	return bands[i].baseStart + line - bands[i].headStart
}

func pinnedBody(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedSignature(ref)
	key.body = ref.function.fingerprint
	return key, ok && key.body != ""
}

func pinnedClosurePosition(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedSignature(ref)
	key.line, key.column = ref.baseLine, ref.function.position.StartColumn
	return key, ok && key.closure && key.line > 0 && key.column > 0 && ref.file.language != Go && ref.file.language != ""
}

func pinnedClosureBody(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedBody(ref)
	return key, ok && key.closure && ref.file.language != Go && ref.file.language != ""
}

func pinnedClosureWithoutParent(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedClosurePosition(ref)
	key.parent, key.column = "", 0
	return key, ok && ref.function.parent != ""
}

func pinnedRenamedBody(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedBody(ref)
	key.name = ""
	return key, ok && !key.closure
}

func unchangedSymbolPosition(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedBody(ref)
	key.line, key.column = ref.function.position.StartLine, ref.function.position.StartColumn
	return key, ok && !ref.file.report && key.line > 0
}

func globalSymbolBody(ref functionRef) (symbolMatchKey, bool) {
	f := ref.function
	return symbolMatchKey{owner: f.owner, signature: f.signature, body: f.fingerprint, closure: f.closure}, f.fingerprint != ""
}

func globalNamedBody(ref functionRef) (symbolMatchKey, bool) {
	key, ok := globalSymbolBody(ref)
	key.name, key.parent = ref.function.name, ref.function.parent
	return key, ok
}

func transferredTypeMember(ref functionRef) (symbolMatchKey, bool) {
	key, ok := globalNamedBody(ref)
	owner := key.owner
	key.owner = ""
	return key, ok && ref.file.language != Go && ref.file.language != "" && owner != "" && key.name != "" &&
		key.signature != "" && key.parent == "" && !key.closure
}

func packageSymbolName(ref functionRef) (symbolMatchKey, bool) {
	f := ref.function
	return symbolMatchKey{scope: path.Dir(ref.file.path), pkg: ref.file.metrics.packageName,
		owner: f.owner, name: f.name, parent: f.parent, closure: f.closure}, true
}

func packageSymbolSignature(ref functionRef) (symbolMatchKey, bool) {
	key, _ := packageSymbolName(ref)
	key.signature = ref.function.signature
	return key, !key.closure && key.name != "init" && key.name != "_" && key.signature != ""
}
