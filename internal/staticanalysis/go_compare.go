package staticanalysis

import (
	"context"
	"path"
)

type goAnalyzedFile struct {
	path            string
	predecessor     string
	baseUnavailable bool
	report          bool
	metrics         goSourceMetrics
}

type goFunctionMatch struct {
	file      string
	function  goFunctionMetrics
	before    *goFunctionMetrics
	ambiguous bool
}

type goFunctionRef struct {
	file     *goAnalyzedFile
	function *goFunctionMetrics
	pairPath string
	blocked  bool
}

type goMatchKey struct {
	scope, pkg, owner, name, parent, signature, body string
	line, column                                     int
	closure                                          bool
}

type goKeyFunc func(goFunctionRef) (goMatchKey, bool)

type goMatchIndex struct {
	index, count int
}

type goPairing struct {
	before, after []goFunctionRef
	used          []bool
	matched       []*goFunctionMetrics
	uncertain     []bool
}

func matchGoFunctions(ctx context.Context, base, head []goAnalyzedFile) ([]goFunctionMatch, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	basePaths, unknownHead := make(map[string]bool, len(base)), map[string]bool{}
	for _, file := range base {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		basePaths[file.path] = file.metrics.complete
	}
	for _, file := range head {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if file.predecessor != "" && (!file.metrics.complete || file.baseUnavailable) {
			unknownHead[file.predecessor] = true
		}
	}
	before := goFunctionRefs(ctx, base, basePaths, unknownHead, false)
	after := goFunctionRefs(ctx, head, basePaths, unknownHead, true)
	pairs := goPairing{before: before, after: after, used: make([]bool, len(before)),
		matched: make([]*goFunctionMetrics, len(after)), uncertain: make([]bool, len(after))}
	// Consume surviving declarations before testing whether an identical body moved or was copied.
	for _, pass := range []struct {
		key              goKeyFunc
		countBlockedHead bool
	}{
		{key: goUnchangedPosition}, {key: goPinnedBody}, {key: goPinnedSignature}, {key: goPinnedName},
		// An unavailable Base can still leave competing evidence in the Head package.
		{key: goPackageSignature, countBlockedHead: true},
		{key: goPinnedRenamedBody}, {key: goGlobalNamedBody}, {key: goGlobalBody},
	} {
		pairs.match(ctx, pass.key, pass.countBlockedHead)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	for _, key := range []goKeyFunc{goPinnedSignature, goPackageName, goGlobalBody} {
		pairs.markUncertain(ctx, key)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	var matches []goFunctionMatch
	for i, ref := range pairs.after {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if ref.file.report {
			matches = append(matches, goFunctionMatch{ref.file.path, *ref.function, pairs.matched[i], ref.blocked || pairs.uncertain[i]})
		}
	}
	return matches, nil
}

func goFunctionRefs(ctx context.Context, files []goAnalyzedFile, basePaths, unknownHead map[string]bool, head bool) []goFunctionRef {
	var refs []goFunctionRef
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
		for j := range file.metrics.functions {
			if ctx.Err() != nil {
				return nil
			}
			refs = append(refs, goFunctionRef{file, &file.metrics.functions[j], pairPath, blocked})
		}
	}
	return refs
}

func (p *goPairing) match(ctx context.Context, key goKeyFunc, countBlockedHead bool) {
	baseIndex := p.oldIndex(ctx, key)
	headIndex := make(map[goMatchKey]goMatchIndex)
	for i, ref := range p.after {
		if ctx.Err() != nil {
			return
		}
		if p.matched[i] != nil || (ref.blocked && !countBlockedHead) {
			continue
		}
		if k, ok := key(ref); ok && baseIndex[k].count != 0 {
			addGoMatchIndex(headIndex, k, i)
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

func (p *goPairing) markUncertain(ctx context.Context, key goKeyFunc) {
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

func (p *goPairing) oldIndex(ctx context.Context, key goKeyFunc) map[goMatchKey]goMatchIndex {
	index := make(map[goMatchKey]goMatchIndex)
	for i, ref := range p.before {
		if ctx.Err() != nil {
			return nil
		}
		if p.used[i] {
			continue
		}
		if k, ok := key(ref); ok {
			addGoMatchIndex(index, k, i)
		}
	}
	return index
}

func addGoMatchIndex(index map[goMatchKey]goMatchIndex, key goMatchKey, at int) {
	index[key] = goMatchIndex{at, index[key].count + 1}
}

func goPinnedSignature(ref goFunctionRef) (goMatchKey, bool) {
	f := ref.function
	return goMatchKey{scope: ref.pairPath, pkg: ref.file.metrics.packageName, owner: f.owner,
		name: f.name, parent: f.parent, signature: f.signature, closure: f.closure}, ref.pairPath != ""
}

func goPinnedName(ref goFunctionRef) (goMatchKey, bool) {
	key, ok := goPinnedSignature(ref)
	key.signature = ""
	return key, ok && !key.closure && key.name != "init" && key.name != "_"
}

func goPinnedBody(ref goFunctionRef) (goMatchKey, bool) {
	key, ok := goPinnedSignature(ref)
	key.body = ref.function.fingerprint
	return key, ok && key.body != ""
}

func goPinnedRenamedBody(ref goFunctionRef) (goMatchKey, bool) {
	key, ok := goPinnedBody(ref)
	key.name = ""
	return key, ok && !key.closure
}

func goUnchangedPosition(ref goFunctionRef) (goMatchKey, bool) {
	key, ok := goPinnedBody(ref)
	key.line, key.column = ref.function.position.StartLine, ref.function.position.StartColumn
	return key, ok && !ref.file.report && key.line > 0
}

func goGlobalBody(ref goFunctionRef) (goMatchKey, bool) {
	f := ref.function
	return goMatchKey{owner: f.owner, signature: f.signature, body: f.fingerprint, closure: f.closure}, f.fingerprint != ""
}

func goGlobalNamedBody(ref goFunctionRef) (goMatchKey, bool) {
	key, ok := goGlobalBody(ref)
	key.name, key.parent = ref.function.name, ref.function.parent
	return key, ok
}

func goPackageName(ref goFunctionRef) (goMatchKey, bool) {
	f := ref.function
	return goMatchKey{scope: path.Dir(ref.file.path), pkg: ref.file.metrics.packageName,
		owner: f.owner, name: f.name, parent: f.parent, closure: f.closure}, true
}

func goPackageSignature(ref goFunctionRef) (goMatchKey, bool) {
	key, _ := goPackageName(ref)
	key.signature = ref.function.signature
	return key, !key.closure && key.name != "init" && key.name != "_" && key.signature != ""
}
