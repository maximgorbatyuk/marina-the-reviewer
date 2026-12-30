package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/token"
	"reflect"
	"strconv"
)

type goBranchCollector struct {
	ctx       context.Context
	file      *token.File
	remaining int
	keys      *branchBuilder
}

func (c *goBranchCollector) collect(site *goMetricSite) branchEvidence {
	if c.remaining <= 0 {
		return branchEvidence{limited: true}
	}
	var evidence branchEvidence
	var stable map[string]token.Pos
	continuations := map[*ast.IfStmt]bool{}
	ast.Inspect(site.body, func(node ast.Node) bool {
		if node == nil || evidence.limited || !c.spend() {
			return false
		}
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.IfStmt:
			if continuations[node] {
				break
			}
			if stable == nil {
				stable = c.stableNames(site)
			}
			evidence.ifChain(c.collectIfChain(node, stable, continuations))
		case *ast.SwitchStmt:
			var selector branchSpan
			if node.Tag != nil {
				selector = c.span(node.Tag)
			}
			evidence.switchCases(selector, c.cases(node.Body))
		case *ast.TypeSwitchStmt:
			evidence.switchCases(c.span(node.Assign), c.cases(node.Body))
		}
		return true
	})
	evidence.limited = evidence.limited || c.remaining <= 0
	return evidence
}

func (c *goBranchCollector) hasBudget() bool {
	return c.remaining > 0 && c.ctx.Err() == nil
}

func (c *goBranchCollector) spend() bool {
	if !c.hasBudget() {
		return false
	}
	c.remaining--
	return true
}

func (c *goBranchCollector) span(node ast.Node) branchSpan {
	return branchSpan{c.file.Offset(node.Pos()), c.file.Offset(node.End())}
}

func (c *goBranchCollector) block(block *ast.BlockStmt) branchArm {
	arm := branchArm{body: c.span(block), empty: c.emptyBody(block.List)}
	if !arm.empty {
		arm.bodyShape = c.shape([]ast.Stmt{block})
	}
	return arm
}

func (c *goBranchCollector) emptyBody(statements []ast.Stmt) bool {
	empty := true
	for _, statement := range statements {
		ast.Inspect(statement, func(node ast.Node) bool {
			if node == nil || !empty {
				return false
			}
			if !c.spend() {
				empty = false
				return false
			}
			switch node.(type) {
			case *ast.BlockStmt, *ast.EmptyStmt:
				return true
			default:
				empty = false
				return false
			}
		})
		if !empty {
			return false
		}
	}
	return true
}

func (c *goBranchCollector) cases(body *ast.BlockStmt) []branchArm {
	var arms []branchArm
	for _, statement := range body.List {
		if !c.spend() {
			break
		}
		clause, ok := statement.(*ast.CaseClause)
		if !ok {
			continue
		}
		first, last := 0, len(clause.Body)-1
		for first <= last && isGoEmptyStatement(clause.Body[first]) {
			if !c.spend() {
				return arms
			}
			first++
		}
		if first > last {
			continue
		}
		for isGoEmptyStatement(clause.Body[last]) {
			if !c.spend() {
				return arms
			}
			last--
		}
		if transition, ok := clause.Body[last].(*ast.BranchStmt); ok && transition.Tok == token.FALLTHROUGH {
			continue
		}
		if c.emptyBody(clause.Body[first : last+1]) {
			continue
		}
		shape := c.shape(clause.Body[first : last+1])
		if shape == "" {
			break
		}
		arms = append(arms, branchArm{
			condition: branchSpan{c.file.Offset(clause.Pos()), c.file.Offset(clause.Colon + 1)},
			body:      branchSpan{c.file.Offset(clause.Body[first].Pos()), c.file.Offset(clause.Body[last].End())},
			bodyShape: shape,
		})
	}
	return arms
}

func isGoEmptyStatement(node ast.Node) bool {
	_, empty := node.(*ast.EmptyStmt)
	return empty
}

func (c *goBranchCollector) shape(statements []ast.Stmt) string {
	// The parsed statement boundaries preserve semicolon insertion without retaining formatting.
	digest := sha256.New()
	for _, statement := range statements {
		ast.Inspect(statement, func(node ast.Node) bool {
			if node == nil {
				writeMetricHashToken(digest, ")", "")
				return true
			}
			if !c.spend() || isGoEmptyStatement(node) {
				return false
			}
			writeMetricHashToken(digest, "(", reflect.TypeOf(node).String())
			return true
		})
	}
	if !c.hasBudget() {
		return ""
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func (c *goBranchCollector) stableCondition(expression ast.Expr, names map[string]token.Pos) bool {
	stable := true
	ast.Inspect(expression, func(node ast.Node) bool {
		if node == nil || !stable {
			return false
		}
		if !c.spend() {
			stable = false
			return false
		}
		switch node := node.(type) {
		case *ast.ParenExpr, *ast.BinaryExpr, *ast.BasicLit:
		case *ast.Ident:
			from, known := names[node.Name]
			stable = known && from <= expression.Pos()
		case *ast.UnaryExpr:
			stable = node.Op != token.AND && node.Op != token.ARROW
		default:
			stable = false
		}
		return stable
	})
	return stable
}

func (c *goBranchCollector) stableNames(site *goMetricSite) map[string]token.Pos {
	names := map[string]token.Pos{}
	for _, fields := range []*ast.FieldList{site.typ.Params, site.typ.Results} {
		if fields == nil {
			continue
		}
		for _, field := range fields.List {
			for _, name := range field.Names {
				if !c.spend() {
					return names
				}
				if name.Name != "_" {
					names[name.Name] = site.body.Pos()
				}
			}
		}
	}
	locals := map[*ast.Ident]bool{}
	declareLocal := func(target ast.Expr, visibleFrom token.Pos) {
		if name, ok := target.(*ast.Ident); ok && name.Name != "_" {
			if _, exists := names[name.Name]; !exists {
				names[name.Name], locals[name] = visibleFrom, true
			}
		}
	}
	for _, statement := range site.body.List {
		if !c.spend() {
			return names
		}
		switch statement := statement.(type) {
		case *ast.AssignStmt:
			if statement.Tok != token.DEFINE {
				continue
			}
			for _, target := range statement.Lhs {
				if !c.spend() {
					return names
				}
				declareLocal(target, statement.End())
			}
		case *ast.DeclStmt:
			declaration, ok := statement.Decl.(*ast.GenDecl)
			if !ok || declaration.Tok != token.VAR {
				continue
			}
			for _, spec := range declaration.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for _, name := range value.Names {
					if !c.spend() {
						return names
					}
					declareLocal(name, value.End())
				}
			}
		}
	}
	invalidate := func(target ast.Expr) {
		if name, ok := ast.Unparen(target).(*ast.Ident); ok && !locals[name] {
			delete(names, name.Name)
		}
	}
	invalidateSubtree := func(node ast.Node) {
		ast.Inspect(node, func(referenced ast.Node) bool {
			if referenced == nil || len(names) == 0 || !c.spend() {
				return false
			}
			if name, ok := referenced.(*ast.Ident); ok {
				invalidate(name)
			}
			return true
		})
	}
	ast.Inspect(site.body, func(node ast.Node) bool {
		if node == nil || len(names) == 0 || !c.spend() {
			return false
		}
		switch node := node.(type) {
		case *ast.AssignStmt:
			if node.Tok == token.DEFINE {
				for _, target := range node.Lhs {
					invalidate(target)
				}
			}
		case *ast.ValueSpec:
			for _, name := range node.Names {
				invalidate(name)
			}
		case *ast.TypeSpec:
			invalidate(node.Name)
		case *ast.RangeStmt:
			if node.Tok == token.DEFINE {
				invalidate(node.Key)
				invalidate(node.Value)
			}
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				invalidateSubtree(node.X)
			}
		case *ast.FuncLit:
			// A closure can expose a binding to code outside the chain.
			invalidateSubtree(node)
			return false
		}
		return true
	})
	return names
}

func (c *goBranchCollector) addConditionBindings(init ast.Stmt, names map[string]string) {
	assign, shortDeclaration := init.(*ast.AssignStmt)
	if c.keys == nil || !shortDeclaration || assign.Tok != token.DEFINE {
		return
	}
	if len(assign.Rhs) != 1 && len(assign.Rhs) != len(assign.Lhs) {
		return
	}
	for slot, target := range assign.Lhs {
		id, named := target.(*ast.Ident)
		if !named || id.Name == "_" {
			continue
		}
		value := slot
		if len(assign.Rhs) == 1 {
			value = 0
		}
		key := c.keys.key(c.span(assign.Rhs[value]))
		if key != "" && len(assign.Rhs) == 1 && len(assign.Lhs) > 1 {
			key += ":" + strconv.Itoa(slot)
		}
		names[id.Name] = key
	}
}

func (c *goBranchCollector) collectIfChain(
	current *ast.IfStmt, stable map[string]token.Pos, continuations map[*ast.IfStmt]bool,
) []branchArm {
	var arms []branchArm
	bindings := map[string]string{}
	for current != nil && c.hasBudget() {
		body := c.block(current.Body)
		body.condition = c.span(current.Cond)
		// Else-if initializers can shadow names inherited from earlier conditions.
		c.addConditionBindings(current.Init, bindings)
		if id, ok := ast.Unparen(current.Cond).(*ast.Ident); ok {
			body.conditionBinding = bindings[id.Name]
		}
		body.stable = current.Init == nil && c.stableCondition(current.Cond, stable)
		if !c.hasBudget() {
			break
		}
		arms = append(arms, body)
		if alternative, ok := current.Else.(*ast.BlockStmt); ok {
			body := c.block(alternative)
			if c.hasBudget() {
				arms = append(arms, body)
			}
		}
		current, _ = current.Else.(*ast.IfStmt)
		if current != nil {
			continuations[current] = true
		}
	}
	return arms
}
