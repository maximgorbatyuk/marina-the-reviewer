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
	context   string
}

type symbolMatchKey struct {
	scope, pkg, owner, name, parent, signature, body string
	line, column                                     int
	closure                                          bool
	context                                          string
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
	transferred   map[int]*functionMetrics
}

func pairFunctions(ctx context.Context, base, head []analyzedSource) (symbolPairing, error) {
	if err := ctx.Err(); err != nil {
		return symbolPairing{}, err
	}
	pairs := indexFunctionRefs(ctx, base, head)
	// Consume surviving declarations before testing whether an identical body moved or was copied.
	pairs.match(ctx, unchangedSymbolPosition, false)
	pairs.matchClosurePermutations(ctx)
	for _, key := range []symbolKeyFunc{
		pinnedClosurePosition, pinnedGoUnchanged, pinnedGoAssignment, pinnedBody, pinnedSignature, pinnedName,
	} {
		pairs.match(ctx, key, false)
	}
	// An unavailable Base can still leave competing evidence in the Head package.
	pairs.match(ctx, packageSymbolSignature, true)
	pairs.match(ctx, goPackageSymbolName, true)
	pairs.matchGoClosureSites(ctx)
	pairs.matchCallbackSites(ctx)
	for _, key := range []symbolKeyFunc{pinnedRenamedBody, globalNamedBody, globalSymbolBody, transferredTypeMember} {
		pairs.match(ctx, key, false)
	}
	pairs.matchJavaCallbackTransfers(ctx)
	if err := ctx.Err(); err != nil {
		return symbolPairing{}, err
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

func indexFunctionRefs(ctx context.Context, base, head []analyzedSource) symbolPairing {
	basePaths, unknownHead := make(map[string]bool, len(base)), map[string]bool{}
	for _, file := range base {
		if err := ctx.Err(); err != nil {
			return symbolPairing{}
		}
		basePaths[file.path] = file.metrics.complete
	}
	for _, file := range head {
		if err := ctx.Err(); err != nil {
			return symbolPairing{}
		}
		if file.predecessor != "" && (!file.metrics.complete || file.baseUnavailable) {
			unknownHead[file.predecessor] = true
		}
	}
	before := functionRefs(ctx, base, basePaths, unknownHead, false)
	after := functionRefs(ctx, head, basePaths, unknownHead, true)
	return symbolPairing{before: before, after: after, used: make([]bool, len(before)),
		matched: make([]*functionMetrics, len(after)), uncertain: make([]bool, len(after))}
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
			before := pairs.matched[i]
			if transfer := pairs.transferred[i]; transfer != nil {
				before = transfer
			}
			match := functionMatch{file: ref.file.path, function: *ref.function, before: before, ambiguous: ref.blocked || pairs.uncertain[i]}
			if !match.ambiguous && match.before != nil {
				if priorPaths == nil {
					priorPaths = make(map[*functionMetrics]string, len(pairs.before))
					for _, prior := range pairs.before {
						priorPaths[prior.function] = prior.file.path
					}
				}
				match.beforePath = priorPaths[match.before]
				compareBranches := len(ref.function.branchIssues) != 0 && len(match.before.branchIssues) != 0
				if ref.file.predecessor == match.beforePath && (compareBranches || len(ref.function.javaMvcChains) != 0) {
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
		ref := functionRef{file: file, pairPath: file.path, blocked: unknownHead[file.path]}
		if head {
			ref.pairPath = file.predecessor
			ref.blocked = file.baseUnavailable || ref.pairPath != "" && !basePaths[ref.pairPath]
		}
		refs = appendSourceFunctionRefs(ctx, refs, ref, head)
	}
	return refs
}

func appendSourceFunctionRefs(ctx context.Context, refs []functionRef, template functionRef, head bool) []functionRef {
	file := template.file
	var lineMap []symbolLineBand
	if head && template.pairPath != "" && file.language != "" {
		lineMap = symbolLineMap(ctx, file.hunks, file.language != Go)
	}
	trackEnclosing := file.language == Go || file.language == Java || file.language == CSharp ||
		file.language == JavaScript || file.language == TypeScript
	var enclosing []int
	for i := range file.metrics.functions {
		if ctx.Err() != nil {
			return nil
		}
		ref := template
		ref.function = &file.metrics.functions[i]
		ref.baseLine = ref.function.position.StartLine
		if lineMap != nil {
			ref.baseLine = projectSymbolLine(lineMap, ref.baseLine)
		}
		ref.enclosing = -1
		if trackEnclosing {
			enclosing, ref.enclosing = enclosingSymbols(refs, enclosing, ref.function.position)
			enclosing = append(enclosing, len(refs))
			if ref.enclosing >= 0 {
				parent := refs[ref.enclosing]
				ref.context = parent.context
				if parent.function.callbackSite != "" {
					ref.context += "/" + parent.function.callbackSite
				}
			}
		}
		refs = append(refs, ref)
	}
	return refs
}

func enclosingSymbols(refs []functionRef, enclosing []int, position Range) ([]int, int) {
	for len(enclosing) > 0 {
		top := enclosing[len(enclosing)-1]
		if enclosesFunction(refs[top].function.position, position) {
			return enclosing, top
		}
		enclosing = enclosing[:len(enclosing)-1]
	}
	return enclosing, -1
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
			name: f.name, parent: f.parent, signature: f.signature, closure: f.closure, context: ref.context},
		ref.pairPath != "" && f.callbackSite == ""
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
	return symbolMatchKey{owner: f.owner, signature: f.signature, body: f.fingerprint, closure: f.closure, context: ref.context},
		f.fingerprint != "" && f.callbackSite == ""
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
		owner: f.owner, name: f.name, parent: f.parent, closure: f.closure, context: ref.context}, f.callbackSite == ""
}

func packageSymbolSignature(ref functionRef) (symbolMatchKey, bool) {
	key, _ := packageSymbolName(ref)
	key.signature = ref.function.signature
	return key, !key.closure && key.name != "init" && key.name != "_" && key.signature != ""
}

func goPackageSymbolName(ref functionRef) (symbolMatchKey, bool) {
	// Ordinary Go declarations cannot overload a name in the same package and receiver.
	if ref.file.language != Go || ref.file.metrics.goConstrained {
		return symbolMatchKey{}, false
	}
	key, ok := packageSymbolSignature(ref)
	key.signature = ""
	return key, ok
}
