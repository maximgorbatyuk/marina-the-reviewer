package staticanalysis

import (
	"context"
	"go/ast"
	"go/token"
	"strconv"
	"strings"
)

func (p *symbolPairing) matchGoClosureSites(ctx context.Context) {
	before := goClosureChildren(ctx, p.before)
	if len(before) == 0 {
		return
	}
	after := goClosureChildren(ctx, p.after)
	lines := map[*analyzedSource][]string{}
	// A matched closure can establish the scope of its own children.
	for i, ref := range p.after {
		if ctx.Err() != nil {
			return
		}
		oldChildren, newChildren := before[p.matched[i]], after[ref.function]
		if len(oldChildren) != 0 && len(newChildren) != 0 {
			p.matchGoClosureSiblings(ctx, oldChildren, newChildren, lines, true)
			p.matchGoClosureSiblings(ctx, oldChildren, newChildren, lines, false)
		}
	}
}

func goClosureChildren(ctx context.Context, refs []functionRef) map[*functionMetrics][]int {
	children := map[*functionMetrics][]int{}
	for i, ref := range refs {
		if ctx.Err() != nil {
			return nil
		}
		if ref.file.language == Go && ref.enclosing >= 0 && ref.function.closure {
			parent := refs[ref.enclosing].function
			children[parent] = append(children[parent], i)
		}
	}
	return children
}

func (p *symbolPairing) matchGoClosureSiblings(
	ctx context.Context, before, after []int, lines map[*analyzedSource][]string, assignments bool,
) {
	oldSites := goClosureSiteIndex(ctx, p.before, before, lines, assignments)
	for site, next := range goClosureSiteIndex(ctx, p.after, after, lines, assignments) {
		if ctx.Err() != nil {
			return
		}
		prior := oldSites[site]
		if prior.count != 1 || next.count != 1 {
			continue
		}
		if p.used[prior.index] || p.matched[next.index] != nil ||
			p.before[prior.index].blocked || p.after[next.index].blocked {
			continue
		}
		p.matched[next.index] = p.before[prior.index].function
		p.used[prior.index] = true
	}
}

func goClosureSiteIndex(ctx context.Context, refs []functionRef, children []int,
	lines map[*analyzedSource][]string, assignments bool) map[symbolMatchKey]symbolMatchIndex {
	sites := map[symbolMatchKey]symbolMatchIndex{}
	for _, i := range children {
		if ctx.Err() != nil {
			return nil
		}
		ref := refs[i]
		if assignments {
			if name := ref.function.goAssignment; name != "" {
				addSymbolMatchIndex(sites, symbolMatchKey{name: name}, i)
			}
			continue
		}
		sourceLines, exists := lines[ref.file]
		if !exists {
			sourceLines = strings.Split(ref.file.metrics.duplicateContent, "\n")
			lines[ref.file] = sourceLines
		}
		line := ref.function.position.StartLine
		if line <= 0 || line > len(sourceLines) {
			continue
		}
		// Identical opening lines can still denote different callbacks in one scope.
		opening := goClosurePrefix(sourceLines[line-1], ref.function.position.StartColumn)
		if opening != "" {
			addSymbolMatchIndex(sites, symbolMatchKey{signature: ref.function.signature, body: opening}, i)
		}
	}
	return sites
}

const maxGoSiteColumn = 4096

func goClosurePrefix(line string, column int) string {
	if column > maxGoSiteColumn {
		return ""
	}
	for offset := range line {
		if column <= 1 {
			if strings.HasPrefix(line[offset:], "func") && offset > 0 {
				return strings.TrimSpace(line[:offset])
			}
			break
		}
		column--
	}
	return strings.TrimSpace(line)
}

func pinnedGoUnchanged(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedBody(ref)
	key.line = ref.baseLine
	key.column = ref.function.position.StartColumn
	return key, ok && ref.file.language == Go && key.closure && key.line > 0
}

func pinnedGoAssignment(ref functionRef) (symbolMatchKey, bool) {
	key, ok := pinnedSignature(ref)
	key.signature = ref.function.goAssignment
	if !ok || ref.file.language != Go || !key.closure {
		return key, false
	}
	return key, key.signature != "" && !strings.Contains(key.parent, "/")
}

func indexGoAssignments(ctx context.Context, targets map[*ast.FuncLit]string, body *ast.BlockStmt) {
	for _, statement := range body.List {
		if ctx.Err() != nil {
			return
		}
		if assign, ok := statement.(*ast.AssignStmt); ok {
			indexGoAssignment(targets, assign)
		}
	}
}

func indexGoAssignment(targets map[*ast.FuncLit]string, assign *ast.AssignStmt) {
	if len(assign.Lhs) != 1 || len(assign.Rhs) != 1 ||
		assign.Tok != token.DEFINE && assign.Tok != token.ASSIGN {
		return
	}
	name, ok := assign.Lhs[0].(*ast.Ident)
	if !ok || name.Name == "_" {
		return
	}
	target := name.Name + assign.Tok.String()
	switch value := ast.Unparen(assign.Rhs[0]).(type) {
	case *ast.FuncLit:
		targets[value] = target
	case *ast.CallExpr:
		callback, slot := onlyGoCallbackArgument(value)
		if callee := goCallName(ast.Unparen(value.Fun)); callback != nil && callee != "" {
			targets[callback] = target + callee + ":" + strconv.Itoa(slot)
		}
	}
}

func onlyGoCallbackArgument(call *ast.CallExpr) (*ast.FuncLit, int) {
	var callback *ast.FuncLit
	slot := -1
	for i, arg := range call.Args {
		if literal, ok := ast.Unparen(arg).(*ast.FuncLit); ok {
			if callback != nil {
				return nil, -1
			}
			callback, slot = literal, i
		}
	}
	return callback, slot
}

func goCallName(expr ast.Expr) string {
	switch callee := expr.(type) {
	case *ast.Ident:
		return callee.Name
	case *ast.SelectorExpr:
		if receiver, ok := callee.X.(*ast.Ident); ok {
			return receiver.Name + "." + callee.Sel.Name
		}
	}
	return ""
}
