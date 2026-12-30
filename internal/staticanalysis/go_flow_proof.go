package staticanalysis

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
)

type goExit uint8

const (
	goFallsThrough goExit = iota
	goExitsBlock
	goExitsFunction
)

type goExitProof struct {
	kind  goExit
	panic bool
}

type goProvenFlow struct {
	bindings  *goBindings
	evidence  *semanticEvidence
	transfers map[*ast.BranchStmt]bool
	exits     map[ast.Stmt]goExitProof
	elseIf    map[*ast.IfStmt]bool
	jumps     bool
}

func (b *goBindings) collect(site *goMetricSite, evidence *semanticEvidence) {
	if b.info == nil {
		for _, id := range []RuleID{UnreachableCode, SelfAssignment, UnusedVariable, RedundantBooleanComparison, UnnecessaryElse} {
			evidence.limitRule(id, "go_semantic_budget_limit")
		}
		return
	}
	b.callable = b.info.Scopes[site.typ]
	flow := goProvenFlow{bindings: b, evidence: evidence, transfers: map[*ast.BranchStmt]bool{}, exits: map[ast.Stmt]goExitProof{}, elseIf: map[*ast.IfStmt]bool{}}
	flow.indexTransfers(site.body)
	if flow.jumps {
		evidence.limitRule(UnreachableCode, "go_label_targets_unresolved")
		evidence.limitRule(UnnecessaryElse, "go_label_targets_unresolved")
	}
	ast.Inspect(site.body, func(node ast.Node) bool {
		if b.ctx.Err() != nil {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BlockStmt:
			flow.sequence(node.List)
		case *ast.CaseClause:
			flow.sequence(node.Body)
		case *ast.CommClause:
			flow.sequence(node.Body)
		case *ast.IfStmt:
			flow.checkElse(node)
		case *ast.AssignStmt:
			b.assignments(node, evidence)
		case *ast.RangeStmt:
			if node.Tok == token.DEFINE {
				b.declared(node.Key, evidence)
				b.declared(node.Value, evidence)
			}
		case *ast.GenDecl:
			if node.Tok == token.VAR {
				for _, spec := range node.Specs {
					if values, ok := spec.(*ast.ValueSpec); ok {
						for _, name := range values.Names {
							b.declared(name, evidence)
						}
					}
				}
			}
		case *ast.BinaryExpr:
			b.comparison(node, evidence)
		}
		return true
	})
}

func (f *goProvenFlow) indexTransfers(body *ast.BlockStmt) {
	type target struct{ loops, selections int }
	frames := []target{{}}
	ast.Inspect(body, func(node ast.Node) bool {
		if node == nil {
			frames = frames[:len(frames)-1]
			return true
		}
		if f.bindings.ctx.Err() != nil {
			return false
		}
		frame := frames[len(frames)-1]
		switch current := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ForStmt, *ast.RangeStmt:
			frame.loops++
		case *ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.SelectStmt:
			frame.selections++
		case *ast.IfStmt:
			if next, ok := current.Else.(*ast.IfStmt); ok {
				f.elseIf[next] = true
			}
		case *ast.LabeledStmt:
			f.jumps = true
		case *ast.BranchStmt:
			if current.Tok == token.GOTO || current.Label != nil {
				f.jumps = true
			}
			f.transfers[current] = current.Tok == token.BREAK && frame.loops+frame.selections > 0 ||
				current.Tok == token.CONTINUE && frame.loops > 0 || current.Tok == token.FALLTHROUGH && frame.selections > 0
		}
		frames = append(frames, frame)
		return true
	})
}

func (f *goProvenFlow) exit(statement ast.Stmt) goExitProof {
	if statement == nil || f.bindings.ctx.Err() != nil {
		return goExitProof{}
	}
	if exit, cached := f.exits[statement]; cached {
		return exit
	}
	var exit goExitProof
	switch node := statement.(type) {
	case *ast.ReturnStmt:
		exit.kind = goExitsFunction
	case *ast.BranchStmt:
		if f.transfers[node] {
			exit.kind = goExitsBlock
		}
	case *ast.IfStmt:
		if node.Else != nil {
			left, right := f.exit(node.Body), f.exit(node.Else)
			exit.kind = min(left.kind, right.kind)
			exit.panic = left.panic || right.panic
		}
	case *ast.BlockStmt:
		for _, child := range node.List {
			if exit = f.exit(child); exit.kind != goFallsThrough {
				break
			}
		}
	case *ast.ExprStmt:
		if call, ok := ast.Unparen(node.X).(*ast.CallExpr); ok && f.bindings.info != nil {
			if identifier, ok := ast.Unparen(call.Fun).(*ast.Ident); ok && f.bindings.info.Uses[identifier] == types.Universe.Lookup("panic") {
				exit = goExitProof{kind: goExitsFunction, panic: true}
			}
		}
	}
	f.exits[statement] = exit
	return exit
}

func (f *goProvenFlow) sequence(statements []ast.Stmt) {
	if f.jumps {
		return
	}
	var prior goExitProof
	for _, statement := range statements {
		if f.bindings.ctx.Err() != nil {
			return
		}
		if prior.kind != goFallsThrough {
			if !isGoEmptyStatement(statement) {
				if key := f.bindings.key(f.evidence, UnreachableCode, statement); key != "" {
					f.evidence.recordPredeclared(UnreachableCode, f.bindings.span(statement), key, "An earlier statement exits this path before this instruction", prior.predeclared())
				}
			}
			continue
		}
		prior = f.exit(statement)
	}
}

func (f *goProvenFlow) checkElse(node *ast.IfStmt) {
	exit := f.exit(node.Body)
	if f.jumps || f.elseIf[node] || node.Init != nil || exit.kind != goExitsFunction {
		return
	}
	alternative, ok := node.Else.(*ast.BlockStmt)
	if !ok {
		return
	}
	start, end := f.bindings.file.Offset(node.Body.End()), f.bindings.file.Offset(alternative.Pos())
	tokens := f.bindings.keys.tokens
	i := sort.Search(len(tokens), func(i int) bool { return tokens[i].start >= start })
	for _, current := range tokens[i:] {
		if current.start >= end {
			break
		}
		if current.spelling == "else" {
			if key := f.bindings.key(f.evidence, UnnecessaryElse, node.Cond); key != "" {
				f.evidence.recordPredeclared(UnnecessaryElse, branchSpan{current.start, current.end}, key, "The first branch exits the function and the else block can keep its own scope", exit.predeclared())
			}
			break
		}
	}
}

func (p goExitProof) predeclared() string {
	if p.panic {
		return "panic"
	}
	return ""
}
