package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"iter"

	"github.com/xo/transit"
)

const rustConditionalCompilation = "rust_conditional_compilation"

type rustBranchContent uint8

const (
	rustBranchEmpty rustBranchContent = iota
	rustBranchExecutable
	rustBranchConditionallyExecutable
)

type rustBranchBinding uint8

const (
	rustBranchUnknown rustBranchBinding = iota
	rustBranchImmutable
	rustBranchBoolean
)

type rustBranchScope struct {
	outer   *rustBranchScope
	names   map[string]rustBranchBinding
	barrier bool
}

func (scope *rustBranchScope) remember(name string, binding rustBranchBinding) {
	if name == "" || name == "_" {
		return
	}
	if scope.names == nil {
		scope.names = map[string]rustBranchBinding{}
	}
	scope.names[name] = binding
}

func (scope *rustBranchScope) resolve(name string) rustBranchBinding {
	for current := scope; current != nil; current = current.outer {
		if binding, ok := current.names[name]; ok {
			return binding
		}
		if current.barrier {
			break
		}
	}
	return rustBranchUnknown
}

type rustBranchCollector struct {
	ctx      context.Context
	source   string
	left     *int
	evidence branchEvidence
}

func collectRustBranches(ctx context.Context, source string, callable, body transit.Node, budget *int, conditional bool) branchEvidence {
	c := rustBranchCollector{ctx: ctx, source: source, left: budget}
	scope := &rustBranchScope{}
	if parameters, ok := callable.ChildByFieldName("parameters"); ok {
		for parameter, gated := range rustBranchChildren(ctx, source, parameters, conditional) {
			if !c.consume() {
				break
			}
			if pattern, ok := parameter.ChildByFieldName("pattern"); ok {
				if gated {
					c.shadowPattern(scope, pattern)
				} else {
					c.declaration(scope, parameter, pattern)
				}
			} else if parameter.Kind() == "identifier" {
				scope.remember(rustName(source, parameter), rustBranchImmutable)
			}
		}
	}
	c.visit(body, "", scope, conditional)
	return c.evidence
}

func (c *rustBranchCollector) consume() bool {
	if *c.left == 0 {
		c.evidence.limited = true
	}
	if c.evidence.limited || c.ctx.Err() != nil {
		return false
	}
	*c.left--
	return true
}

func (c *rustBranchCollector) visit(node transit.Node, parentKind string, scope *rustBranchScope, conditional bool) {
	kind := node.Kind()
	if !c.consume() || rustComment(kind) || rustMacro(kind) || rustCallable(kind) {
		return
	}
	switch kind {
	case "const_item", "static_item", "const_block", "mod_item", "impl_item", "trait_item":
		return
	case "block":
		scope = &rustBranchScope{outer: scope}
		if items := rustBlockValueScope(c.ctx, c.source, node, nil); items != nil {
			for name := range items.names {
				scope.remember(name, rustBranchUnknown)
			}
			scope.barrier = items.wildcard
		}
	case "if_expression":
		if parentKind != "else_clause" {
			c.recordIf(node, scope, conditional)
		}
	case "match_expression":
		c.recordMatch(node, conditional)
	case "match_arm":
		scope = &rustBranchScope{outer: scope}
		if pattern, ok := node.ChildByFieldName("pattern"); ok {
			c.shadowPattern(scope, rustFirstNamed(pattern))
		}
	case "let_chain":
		scope = &rustBranchScope{outer: scope}
	}
	var branchBody, branchPattern transit.Node
	switch kind {
	case "if_expression", "while_expression":
		if kind == "if_expression" {
			branchBody, _ = node.ChildByFieldName("consequence")
		} else {
			branchBody, _ = node.ChildByFieldName("body")
		}
		branchPattern, _ = node.ChildByFieldName("condition")
	case "for_expression":
		branchBody, _ = node.ChildByFieldName("body")
		branchPattern, _ = node.ChildByFieldName("pattern")
	}
	for child, gated := range rustBranchChildren(c.ctx, c.source, node, conditional) {
		if c.evidence.limited || c.ctx.Err() != nil {
			break
		}
		current := scope
		if branchBody != (transit.Node{}) && child.Equal(branchBody) {
			current = &rustBranchScope{outer: scope}
			if kind == "for_expression" {
				c.shadowPattern(current, branchPattern)
			} else {
				c.shadowLetConditions(current, branchPattern)
			}
		}
		c.visit(child, kind, current, gated)
		if kind == "let_chain" {
			c.shadowLetConditions(scope, child)
		}
		if kind == "block" {
			if child.Kind() == "let_declaration" {
				if pattern, ok := child.ChildByFieldName("pattern"); ok {
					if gated {
						c.shadowPattern(scope, pattern)
					} else {
						c.declaration(scope, child, pattern)
					}
				}
			}
			if child.Kind() == "macro_invocation" ||
				child.Kind() == "expression_statement" && rustFirstNamed(child).Kind() == "macro_invocation" {
				// A statement macro can introduce a binding from a caller-supplied identifier.
				clear(scope.names)
				scope.barrier = true
			}
		}
	}
}

func rustBranchChildren(ctx context.Context, source string, node transit.Node, inherited bool) iter.Seq2[transit.Node, bool] {
	return func(yield func(transit.Node, bool) bool) {
		pending := false
		for child := range node.NamedChildren() {
			if ctx.Err() != nil {
				return
			}
			gated := inherited || pending
			switch child.Kind() {
			case "attribute_item":
				pending = pending || rustConditionalAttribute(source, child)
			case "inner_attribute_item":
				inherited = inherited || rustConditionalAttribute(source, child)
			case "match_arm":
				// Transit stores an arm's outer attributes inside the arm instead of beside it.
				gated = gated || rustMatchArmConditional(ctx, source, child)
				pending = false
			default:
				if !rustComment(child.Kind()) {
					pending = false
				}
			}
			if !yield(child, gated) {
				return
			}
		}
	}
}

func rustMatchArmConditional(ctx context.Context, source string, arm transit.Node) bool {
	for child := range arm.NamedChildren() {
		if ctx.Err() != nil {
			return false
		}
		if rustComment(child.Kind()) {
			continue
		}
		if child.Kind() != "attribute_item" {
			break
		}
		if rustConditionalAttribute(source, child) {
			return true
		}
	}
	return false
}

func rustConditionalAttribute(source string, node transit.Node) bool {
	if attribute := rustFirstNamed(node); attribute != (transit.Node{}) {
		name := rustName(source, rustFirstNamed(attribute))
		return name == "cfg" || name == "cfg_attr"
	}
	return false
}

func (c *rustBranchCollector) declaration(scope *rustBranchScope, node, pattern transit.Node) {
	_, hasAlternative := node.ChildByFieldName("alternative")
	if pattern.Kind() != "identifier" || hasAlternative || rustFirstNamed(node).Kind() == "mutable_specifier" {
		c.shadowPattern(scope, pattern)
		return
	}
	binding := rustBranchImmutable
	if _, annotated := node.ChildByFieldName("type"); !annotated {
		if value, ok := node.ChildByFieldName("value"); ok && c.stableCondition(value, scope, false) {
			binding = rustBranchBoolean
		}
	}
	scope.remember(rustName(c.source, pattern), binding)
}

func (c *rustBranchCollector) shadowPattern(scope *rustBranchScope, pattern transit.Node) {
	if pattern == (transit.Node{}) || !c.consume() {
		return
	}
	switch pattern.Kind() {
	case "identifier", "shorthand_field_identifier":
		scope.remember(rustName(c.source, pattern), rustBranchUnknown)
	default:
		for child := range pattern.NamedChildren() {
			c.shadowPattern(scope, child)
		}
	}
}

func (c *rustBranchCollector) shadowLetConditions(scope *rustBranchScope, condition transit.Node) {
	if condition == (transit.Node{}) || !c.consume() {
		return
	}
	switch condition.Kind() {
	case "let_condition":
		pattern, _ := condition.ChildByFieldName("pattern")
		c.shadowPattern(scope, pattern)
	case "let_chain":
		for child := range condition.NamedChildren() {
			c.shadowLetConditions(scope, child)
		}
	}
}

func (c *rustBranchCollector) stableCondition(node transit.Node, scope *rustBranchScope, requiredBool bool) bool {
	if node == (transit.Node{}) || !c.consume() {
		return false
	}
	switch node.Kind() {
	case "boolean_literal":
		return true
	case "identifier":
		binding := scope.resolve(rustName(c.source, node))
		// An if condition or logical operand is a boolean in well-formed Rust.
		return binding == rustBranchBoolean || requiredBool && binding == rustBranchImmutable
	case "parenthesized_expression":
		return c.stableCondition(rustFirstNamed(node), scope, requiredBool)
	case "binary_expression":
		operator, ok := node.ChildByFieldName("operator")
		if !ok || !rustBooleanOperator(operator.Kind()) {
			return false
		}
		left, _ := node.ChildByFieldName("left")
		right, _ := node.ChildByFieldName("right")
		return c.stableCondition(left, scope, true) && c.stableCondition(right, scope, true)
	case "unary_expression":
		for child := range node.Children() {
			// An explicit type name can shadow primitive bool and overload Not.
			if child.Kind() == "!" {
				return c.stableCondition(rustFirstNamed(node), scope, false)
			}
		}
	}
	return false
}

func (c *rustBranchCollector) recordIf(node transit.Node, scope *rustBranchScope, conditional bool) {
	var arms []branchArm
	unknownBodies, executableBodies := 0, 0
	addArm := func(condition, body transit.Node, content rustBranchContent) {
		unknown := content == rustBranchConditionallyExecutable
		arm := c.arm(body, content == rustBranchEmpty, conditional || unknown)
		arm.condition = rustBranchSpan(condition)
		if unknown {
			// Keep the guard available even when its body cannot be compared.
			arm.body = branchSpan{}
			unknownBodies++
		} else if content == rustBranchExecutable {
			executableBodies++
		}
		if !conditional {
			arm.stable = c.stableCondition(condition, scope, true)
		}
		arms = append(arms, arm)
	}
	for current := node; current != (transit.Node{}) && c.consume(); {
		condition, _ := current.ChildByFieldName("condition")
		body, _ := current.ChildByFieldName("consequence")
		alternative, _ := current.ChildByFieldName("alternative")
		if body == (transit.Node{}) {
			return
		}
		content := c.branchContent(body)
		if len(arms) == 0 && alternative == (transit.Node{}) && content == rustBranchExecutable {
			return
		}
		addArm(condition, body, content)
		if alternative == (transit.Node{}) {
			break
		}
		current = rustFirstNamed(alternative)
		if current != (transit.Node{}) && current.Kind() == "block" {
			addArm(transit.Node{}, current, c.branchContent(current))
			break
		}
	}
	if unknownBodies != 0 {
		c.evidence.limitRule(EmptyConditionalBlock, rustConditionalCompilation)
		if unknownBodies+executableBodies > 1 {
			c.evidence.limitRule(IdenticalBranches, rustConditionalCompilation)
		}
	}
	if conditional {
		c.limitConditionalIf(arms)
	} else if !c.evidence.limited {
		c.evidence.ifChain(arms)
	}
}

func (c *rustBranchCollector) limitConditionalIf(arms []branchArm) {
	conditions, nonempty := 0, 0
	for _, arm := range arms {
		if arm.condition.valid() {
			conditions++
		}
		if arm.empty {
			c.evidence.limitRule(EmptyConditionalBlock, rustConditionalCompilation)
		} else {
			nonempty++
		}
	}
	if conditions > 1 {
		c.evidence.limitRule(DuplicateConditions, rustConditionalCompilation)
	}
	if nonempty > 1 {
		c.evidence.limitRule(IdenticalBranches, rustConditionalCompilation)
	}
}

func (c *rustBranchCollector) recordMatch(node transit.Node, conditional bool) {
	selector, _ := node.ChildByFieldName("value")
	selectorSpan := rustBranchSpan(selector)
	body, ok := node.ChildByFieldName("body")
	if !ok {
		return
	}
	var arms []branchArm
	gatedArms := 0
	for arm, gated := range rustBranchChildren(c.ctx, c.source, body, conditional) {
		if !c.consume() {
			break
		}
		if value, ok := arm.ChildByFieldName("value"); ok && arm.Kind() == "match_arm" {
			content := c.branchContent(value)
			if value.Kind() == "unit_expression" || content == rustBranchEmpty {
				continue
			}
			if gated || content == rustBranchConditionallyExecutable {
				gatedArms++
				continue
			}
			pattern, _ := arm.ChildByFieldName("pattern")
			item := c.arm(value, false, false)
			item.condition = rustBranchSpan(pattern)
			arms = append(arms, item)
		}
	}
	if gatedArms != 0 && gatedArms+len(arms) > 1 {
		if conditional || !selectorSpan.valid() {
			c.evidence.limitRule(DuplicateSwitchCases, rustConditionalCompilation)
		} else {
			c.evidence.limitedSwitch(selectorSpan)
		}
	}
	if !c.evidence.limited {
		c.evidence.switchCases(selectorSpan, arms)
	}
}

func (c *rustBranchCollector) branchContent(body transit.Node) rustBranchContent {
	if body == (transit.Node{}) || !c.consume() {
		return rustBranchConditionallyExecutable
	}
	switch body.Kind() {
	case "expression_statement":
		return c.branchContent(rustFirstNamed(body))
	case "block":
		content := rustBranchEmpty
		for child, gated := range rustBranchChildren(c.ctx, c.source, body, false) {
			if !c.consume() {
				return rustBranchConditionallyExecutable
			}
			kind := child.Kind()
			if rustComment(kind) || kind == "empty_statement" || kind == "attribute_item" || kind == "inner_attribute_item" {
				continue
			}
			childContent := c.branchContent(child)
			if childContent == rustBranchExecutable && !gated {
				return rustBranchExecutable
			}
			if childContent != rustBranchEmpty {
				content = rustBranchConditionallyExecutable
			}
		}
		return content
	}
	return rustBranchExecutable
}

func rustBranchSpan(node transit.Node) branchSpan {
	if node == (transit.Node{}) {
		return branchSpan{}
	}
	return branchSpan{node.StartByte(), node.EndByte()}
}

func (c *rustBranchCollector) arm(node transit.Node, empty, conditional bool) branchArm {
	arm := branchArm{body: rustBranchSpan(node), empty: empty}
	if empty || conditional {
		return arm
	}
	digest := sha256.New()
	var visit func(transit.Node)
	visit = func(current transit.Node) {
		if !c.consume() || rustComment(current.Kind()) {
			return
		}
		writeMetricHashToken(digest, "open", current.Kind())
		for child := range current.NamedChildren() {
			if c.evidence.limited || c.ctx.Err() != nil {
				break
			}
			visit(child)
		}
		writeMetricHashToken(digest, "close", current.Kind())
	}
	visit(node)
	arm.bodyShape = hex.EncodeToString(digest.Sum(nil))
	return arm
}

func rustBranchRegion(ctx context.Context, source string, node transit.Node, scope rustMetricScope, budget *int) (treeMetricSite, bool) {
	body, ok := node.ChildByFieldName("value")
	if node.Kind() == "const_block" {
		body, ok = node.ChildByFieldName("body")
	}
	if !ok {
		return treeMetricSite{}, false
	}
	name := ""
	if declared, exists := node.ChildByFieldName("name"); exists {
		name = rustName(source, declared)
	}
	evidence := collectRustBranches(ctx, source, node, body, budget, scope.conditional)
	return newBranchRegion(scope.owner, name, node.Kind(), scope.function, rustBranchSpan(body), evidence), true
}
