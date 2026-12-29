package staticanalysis

import (
	"context"

	"github.com/xo/transit"
)

func javaLogicalOperator(node transit.Node) (transit.Node, bool) {
	if node.Kind() != "binary_expression" {
		return transit.Node{}, false
	}
	operator, ok := node.ChildByFieldName("operator")
	return operator, ok && (operator.Kind() == "&&" || operator.Kind() == "||")
}

func javaLocalBindings(ctx context.Context, node transit.Node, source []byte) int {
	switch node.Kind() {
	case "local_variable_declaration":
		count := 0
		for binding := range node.ChildrenByFieldName("declarator") {
			if ctx.Err() != nil {
				return 0
			}
			name, ok := binding.ChildByFieldName("name")
			if ok && name.Kind() == "identifier" && name.Text(source) != "_" {
				count++
			}
		}
		return count
	case "enhanced_for_statement", "catch_formal_parameter", "resource", "instanceof_expression":
		name, ok := node.ChildByFieldName("name")
		if ok && name.Kind() == "identifier" && name.Text(source) != "_" {
			return 1
		}
	case "type_pattern", "record_pattern_component":
		for child := range node.NamedChildren() {
			if child.Kind() == "identifier" && child.Text(source) != "_" {
				return 1
			}
		}
	}
	return 0
}

func javaSwitchBranches(ctx context.Context, block transit.Node) int {
	count, pendingCase := 0, false
	for branch := range block.NamedChildren() {
		if ctx.Err() != nil {
			return 0
		}
		switch branch.Kind() {
		case "switch_rule":
			count++
		case "switch_block_statement_group":
			// Adjacent labels without statements share the next body.
			for child := range branch.NamedChildren() {
				if ctx.Err() != nil {
					return 0
				}
				if child.Kind() == "switch_label" {
					if label, ok := child.Child(0); ok && label.Kind() == "case" {
						pendingCase = true
					}
				} else if !javaComment(child.Kind()) {
					count++
					pendingCase = false
					break
				}
			}
		}
	}
	if pendingCase {
		count++
	}
	return count
}

func javaSwitchStatement(parent, child transit.Node) bool {
	// The grammar uses switch_expression for both a statement and a value-producing expression.
	switch parent.Kind() {
	case "block", "constructor_body", "labeled_statement", "switch_block_statement_group":
		return true
	case "if_statement":
		consequence, _ := parent.ChildByFieldName("consequence")
		alternative, _ := parent.ChildByFieldName("alternative")
		return child.Equal(consequence) || child.Equal(alternative)
	case "while_statement", "for_statement", "enhanced_for_statement", "do_statement":
		body, _ := parent.ChildByFieldName("body")
		return child.Equal(body)
	default:
		return false
	}
}

func javaCall(kind string) bool {
	return kind == "method_invocation" || kind == "object_creation_expression" || kind == "explicit_constructor_invocation"
}

func javaChainReceivers(node transit.Node) (receiver, alternate transit.Node) {
	switch node.Kind() {
	case "method_invocation", "field_access", "explicit_constructor_invocation":
		receiver, _ = node.ChildByFieldName("object")
	case "array_access":
		receiver, _ = node.ChildByFieldName("array")
	case "cast_expression":
		receiver, _ = node.ChildByFieldName("value")
	case "parenthesized_expression":
		for child := range node.NamedChildren() {
			if !javaComment(child.Kind()) {
				receiver = child
				break
			}
		}
	case "ternary_expression":
		receiver, _ = node.ChildByFieldName("consequence")
		alternate, _ = node.ChildByFieldName("alternative")
	case "object_creation_expression":
		for child := range node.Children() {
			if !javaComment(child.Kind()) {
				if child.IsNamed() {
					receiver = child
				}
				break
			}
		}
	}
	return receiver, alternate
}
