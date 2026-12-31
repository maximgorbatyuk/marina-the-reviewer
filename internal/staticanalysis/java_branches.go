package staticanalysis

import (
	"context"

	"github.com/xo/transit"
)

func javaBranchSpan(node transit.Node) branchSpan {
	return branchSpan{node.StartByte(), node.EndByte()}
}

func collectJavaBranches(ctx context.Context, node transit.Node, source []byte, primitives map[string]bool, scope *javaFlowScope, evidence *branchEvidence) {
	switch node.Kind() {
	case "if_statement":
		if !scope.elseIf {
			evidence.ifChain(javaIfBranches(ctx, node, source, primitives))
		}
	case "switch_expression":
		selector, _ := node.ChildByFieldName("condition")
		block, _ := node.ChildByFieldName("body")
		evidence.switchCases(javaBranchSpan(selector), javaSwitchArms(ctx, block))
	case "catch_clause":
		if body, ok := node.ChildByFieldName("body"); ok && javaEmptyBranch(ctx, body) {
			evidence.emptyCatch(branchSpan{node.StartByte(), body.StartByte()}, javaBranchSpan(body), scope.tryBody)
		}
	case "ternary_expression":
		span := javaBranchSpan(node)
		condition, hasCondition := node.ChildByFieldName("condition")
		alternative, hasAlternative := node.ChildByFieldName("alternative")
		if !hasCondition || !hasAlternative {
			return
		}
		conditionSpan := javaBranchSpan(condition)
		if scope.ternary.valid() {
			actions := transitTernaryActions(scope.ternaryNode, node, javaTernaryAction)
			evidence.nestedTernary(scope.ternaryCondition, conditionSpan, scope.ternary, span, scope.ternaryAlternative, actions)
		}
		scope.ternary, scope.ternaryCondition, scope.ternaryAlternative = span, conditionSpan, javaBranchSpan(alternative)
		scope.ternaryNode = node
	}
}

func javaIfBranches(ctx context.Context, root transit.Node, source []byte, primitives map[string]bool) []branchArm {
	var arms []branchArm
	for node := root; ctx.Err() == nil; {
		condition, _ := node.ChildByFieldName("condition")
		body, _ := node.ChildByFieldName("consequence")
		arms = append(arms, branchArm{
			condition: javaBranchSpan(condition), body: javaBranchSpan(body),
			stable: javaPrimitiveExpression(ctx, condition, source, primitives),
			empty:  javaEmptyBranch(ctx, body),
		})
		alternative, ok := node.ChildByFieldName("alternative")
		if !ok {
			break
		}
		if alternative.Kind() != "if_statement" {
			arms = append(arms, branchArm{body: javaBranchSpan(alternative), empty: javaEmptyBranch(ctx, alternative)})
			break
		}
		node = alternative
	}
	return arms
}

func javaEmptyBranch(ctx context.Context, node transit.Node) bool {
	switch node.Kind() {
	case ";":
		return true
	case "block":
		for statement := range node.NamedChildren() {
			if ctx.Err() != nil || !javaComment(statement.Kind()) && !javaEmptyBranch(ctx, statement) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func javaSwitchArms(ctx context.Context, block transit.Node) []branchArm {
	var arms []branchArm
	var firstLabel transit.Node
	incoming := false
	for group := range block.NamedChildren() {
		if ctx.Err() != nil {
			return nil
		}
		kind := group.Kind()
		if kind != "switch_rule" && kind != "switch_block_statement_group" {
			continue
		}
		var span branchSpan
		var last transit.Node
		empty := true
		for child := range group.Children() {
			if ctx.Err() != nil {
				return nil
			}
			switch child.Kind() {
			case "switch_label":
				if firstLabel.Equal(transit.Node{}) {
					firstLabel = child
				}
				continue
			case ":", "->", "line_comment", "block_comment":
				continue
			}
			if !span.valid() {
				span.start = child.StartByte()
			}
			span.end = child.EndByte()
			last = child
			empty = empty && javaEmptyBranch(ctx, child)
		}
		if !span.valid() || empty && kind == "switch_block_statement_group" {
			continue
		}
		label := branchSpan{}
		if !firstLabel.Equal(transit.Node{}) {
			label = branchSpan{firstLabel.StartByte(), span.start}
			firstLabel = transit.Node{}
		}
		outgoing := kind == "switch_block_statement_group" && !javaSwitchExit(ctx, last)
		// Incoming fallthrough can make a body only part of an earlier branch's execution.
		arms = append(arms, branchArm{condition: label, body: span, empty: empty, fallsThrough: incoming || outgoing})
		incoming = outgoing
	}
	return arms
}

func javaSwitchExit(ctx context.Context, node transit.Node) bool {
	if ctx.Err() != nil {
		return false
	}
	switch node.Kind() {
	case "break_statement", "continue_statement", "return_statement", "throw_statement", "yield_statement":
		return true
	case "if_statement":
		consequence, hasConsequence := node.ChildByFieldName("consequence")
		alternative, hasAlternative := node.ChildByFieldName("alternative")
		return hasConsequence && hasAlternative && javaSwitchExit(ctx, consequence) && javaSwitchExit(ctx, alternative)
	case "block":
		var last transit.Node
		for child := range node.NamedChildren() {
			if ctx.Err() != nil {
				return false
			}
			if !javaComment(child.Kind()) {
				last = child
			}
		}
		return !last.Equal(transit.Node{}) && javaSwitchExit(ctx, last)
	default:
		return false
	}
}

func javaPrimitiveType(typ transit.Node) bool {
	if typ.Equal(transit.Node{}) {
		return false
	}
	switch typ.Kind() {
	case "boolean_type", "integral_type", "floating_point_type":
		return true
	default:
		return false
	}
}

func javaPrimitiveBinding(binding, typ transit.Node, source []byte) string {
	_, array := binding.ChildByFieldName("dimensions")
	if name, ok := binding.ChildByFieldName("name"); ok && !array && javaPrimitiveType(typ) && name.Kind() == "identifier" {
		return name.Text(source)
	}
	return ""
}

func javaPrimitiveParameters(ctx context.Context, parameters transit.Node, source []byte) map[string]bool {
	names := map[string]bool{}
	if parameters.Equal(transit.Node{}) {
		return names
	}
	for parameter := range parameters.NamedChildren() {
		if ctx.Err() != nil {
			break
		}
		if parameter.Kind() == "formal_parameter" {
			typ, _ := parameter.ChildByFieldName("type")
			if name := javaPrimitiveBinding(parameter, typ, source); name != "" {
				names[name] = true
			}
		}
	}
	return names
}

func javaAddPrimitiveLocals(ctx context.Context, declaration transit.Node, source []byte, names map[string]bool, locals []string) []string {
	typ, _ := declaration.ChildByFieldName("type")
	if javaPrimitiveType(typ) {
		for binding := range declaration.ChildrenByFieldName("declarator") {
			if ctx.Err() != nil {
				break
			}
			if name := javaPrimitiveBinding(binding, typ, source); name != "" && !names[name] {
				names[name] = true
				locals = append(locals, name)
			}
		}
	}
	return locals
}

func javaPrimitiveExpression(ctx context.Context, node transit.Node, source []byte, primitives map[string]bool) bool {
	if ctx.Err() != nil {
		return false
	}
	switch node.Kind() {
	case "identifier":
		return primitives[node.Text(source)]
	case "true", "false", "character_literal", "decimal_integer_literal", "hex_integer_literal",
		"octal_integer_literal", "binary_integer_literal", "decimal_floating_point_literal", "hex_floating_point_literal":
		return true
	case "parenthesized_expression":
		for inner := range node.NamedChildren() {
			if !javaComment(inner.Kind()) {
				return javaPrimitiveExpression(ctx, inner, source, primitives)
			}
		}
	case "unary_expression":
		if operand, ok := node.ChildByFieldName("operand"); ok {
			return javaPrimitiveExpression(ctx, operand, source, primitives)
		}
	case "binary_expression":
		operator, _ := node.ChildByFieldName("operator")
		switch operator.Kind() {
		case "&&", "||", "&", "|", "^", "==", "!=", "<", "<=", ">", ">=", "+", "-", "*", "<<", ">>", ">>>":
			left, _ := node.ChildByFieldName("left")
			right, _ := node.ChildByFieldName("right")
			return javaPrimitiveExpression(ctx, left, source, primitives) && javaPrimitiveExpression(ctx, right, source, primitives)
		}
	case "cast_expression":
		typ, _ := node.ChildByFieldName("type")
		value, _ := node.ChildByFieldName("value")
		return javaPrimitiveType(typ) && javaPrimitiveExpression(ctx, value, source, primitives)
	}
	return false
}

func javaBranchRegion(ctx context.Context, input javaLexicalInput, node transit.Node, parent string, scope javaMetricScope) (treeMetricSite, bool) {
	body, kind, name := node, node.Kind(), ""
	switch {
	case kind == "block" && (parent == "class_body" || parent == "enum_body_declarations"):
	case kind == "static_initializer":
	case kind == "argument_list" && parent == "enum_constant":
	case kind == "variable_declarator" && (parent == "field_declaration" || parent == "constant_declaration"):
		var ok bool
		body, ok = node.ChildByFieldName("value")
		if !ok {
			return treeMetricSite{}, false
		}
		if field, ok := node.ChildByFieldName("name"); ok {
			name = field.Text(input.data)
		}
	default:
		return treeMetricSite{}, false
	}
	evidence := measureJavaFlow(ctx, body, transit.Node{}, input.data).branches
	evidence.relocate(input.originalOffset)
	span := branchSpan{input.originalOffset(body.StartByte()), input.originalOffset(body.EndByte())}
	return newBranchRegion(scope.owner, name, kind, scope.enclosing, span, evidence), true
}
