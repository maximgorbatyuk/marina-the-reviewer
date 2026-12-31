package staticanalysis

import (
	"context"
	"strings"
)

func (p *symbolPairing) matchCallbackSites(ctx context.Context) {
	type siteKey struct{ path, owner, site string }
	baseChildren := map[*functionMetrics][]int{}
	headChildren := map[int][]int{}
	for i, ref := range p.before {
		if ref.function.callbackSite != "" && !ref.blocked && !p.used[i] {
			var parent *functionMetrics
			if ref.enclosing >= 0 {
				parent = p.before[ref.enclosing].function
			}
			baseChildren[parent] = append(baseChildren[parent], i)
		}
	}
	for i, ref := range p.after {
		if ref.function.callbackSite != "" && !ref.blocked && p.matched[i] == nil {
			headChildren[ref.enclosing] = append(headChildren[ref.enclosing], i)
		}
	}
	match := func(parent *functionMetrics, head []int) {
		old := map[siteKey]symbolMatchIndex{}
		current := map[siteKey]symbolMatchIndex{}
		add := func(index map[siteKey]symbolMatchIndex, ref functionRef, i int) {
			if ref.pairPath != "" {
				key := siteKey{ref.pairPath, ref.function.owner, ref.function.callbackSite}
				index[key] = symbolMatchIndex{i, index[key].count + 1}
			}
		}
		for _, i := range baseChildren[parent] {
			if !p.used[i] {
				add(old, p.before[i], i)
			}
		}
		for _, i := range head {
			add(current, p.after[i], i)
		}
		for _, i := range head {
			ref := p.after[i]
			key := siteKey{ref.pairPath, ref.function.owner, ref.function.callbackSite}
			prior := old[key]
			if prior.count == 1 && current[key].count == 1 {
				p.matched[i], p.used[prior.index] = p.before[prior.index].function, true
			} else if prior.count != 0 {
				p.uncertain[i] = true
			}
		}
	}
	match(nil, headChildren[-1])
	for i, ref := range p.after {
		if ctx.Err() != nil {
			return
		}
		if ref.enclosing >= 0 && ref.context != "" && p.uncertain[ref.enclosing] {
			p.uncertain[i] = true
		}
		if len(headChildren[i]) == 0 {
			continue
		}
		if p.matched[i] != nil {
			match(p.matched[i], headChildren[i])
		} else if p.after[i].pairPath != "" {
			for _, child := range headChildren[i] {
				p.uncertain[child] = true
			}
		}
	}
}

func (p *symbolPairing) matchJavaCallbackTransfers(ctx context.Context) {
	type overloadKey struct {
		file, owner, name string
		arity             int
	}
	type callbackKey struct {
		file, owner, method, signature, site string
	}
	overloads := map[overloadKey]symbolMatchIndex{}
	priorParents := map[*functionMetrics]int{}
	oldCallbacks := map[callbackKey]symbolMatchIndex{}
	newCallbacks := map[int][]int{}
	keyFor := func(ref, parent functionRef) callbackKey {
		return callbackKey{ref.pairPath, parent.function.owner, parent.function.name,
			ref.function.signature, ref.function.javaCallbackSite}
	}
	for i, ref := range p.before {
		if ctx.Err() != nil {
			return
		}
		if ref.file.language != Java || ref.blocked {
			continue
		}
		priorParents[ref.function] = i
		if ref.enclosing >= 0 && ref.function.javaCallbackSite != "" && !p.used[i] {
			key := keyFor(ref, p.before[ref.enclosing])
			oldCallbacks[key] = symbolMatchIndex{i, oldCallbacks[key].count + 1}
		}
	}
	for i, ref := range p.after {
		if ctx.Err() != nil {
			return
		}
		if ref.file.language != Java || ref.blocked || ref.pairPath == "" {
			continue
		}
		f := ref.function
		if !f.closure {
			key := overloadKey{ref.file.path, f.owner, f.name, f.values[MaxParameters]}
			overloads[key] = symbolMatchIndex{i, overloads[key].count + 1}
		}
		if ref.enclosing >= 0 && f.javaCallbackSite != "" && p.matched[i] == nil {
			newCallbacks[ref.enclosing] = append(newCallbacks[ref.enclosing], i)
		}
	}
	for i, wrapper := range p.after {
		if ctx.Err() != nil {
			return
		}
		f, old := wrapper.function, p.matched[i]
		if f.javaForwardArity == 0 || old == nil || old.javaForwardArity != 0 {
			continue
		}
		key := overloadKey{wrapper.file.path, f.owner, f.name, f.javaForwardArity}
		overload := overloads[key]
		parent, known := priorParents[old]
		if overload.count != 1 || !known || p.matched[overload.index] != nil || len(newCallbacks[overload.index]) == 0 {
			continue
		}
		target := p.after[overload.index]
		if !javaTransferredBodyAnchor(ctx, p.before[parent], target) {
			continue
		}
		counts := map[callbackKey]int{}
		for _, candidate := range newCallbacks[overload.index] {
			counts[keyFor(p.after[candidate], target)]++
		}
		for _, candidate := range newCallbacks[overload.index] {
			key := keyFor(p.after[candidate], target)
			prior := oldCallbacks[key]
			if prior.count == 1 && p.before[prior.index].enclosing == parent && counts[key] == 1 && !p.used[prior.index] {
				p.matched[candidate], p.used[prior.index] = p.before[prior.index].function, true
				p.uncertain[candidate] = false
				if p.transferred == nil {
					p.transferred = map[int]*functionMetrics{}
				}
				p.transferred[overload.index] = old
			}
		}
	}
	for enclosing, callbacks := range newCallbacks {
		for _, candidate := range callbacks {
			if p.matched[candidate] == nil && oldCallbacks[keyFor(p.after[candidate], p.after[enclosing])].count != 0 {
				p.uncertain[candidate] = true
			}
		}
	}
}

func javaTransferredBodyAnchor(ctx context.Context, before, after functionRef) bool {
	if before.file.path != after.pairPath || len(after.file.hunks) == 0 {
		return false
	}
	bands := symbolLineMap(ctx, after.file.hunks, false)
	old, current := before.function.position, after.function.position
	lines := strings.Split(after.file.metrics.duplicateContent, "\n")
	for line := current.StartLine + 1; line < current.EndLine && line <= len(lines); line++ {
		if ctx.Err() != nil {
			return false
		}
		prior := projectSymbolLine(bands, line)
		if prior <= old.StartLine || prior >= old.EndLine {
			continue
		}
		raw := strings.TrimSpace(lines[line-1])
		if len(raw) > 2 && !strings.HasPrefix(raw, "//") && !strings.HasPrefix(raw, "*") &&
			!strings.HasPrefix(raw, "/*") && strings.ContainsAny(raw, "();=") {
			return true
		}
	}
	return false
}
