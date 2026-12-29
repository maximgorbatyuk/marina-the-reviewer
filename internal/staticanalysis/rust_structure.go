package staticanalysis

import (
	"context"

	"github.com/xo/transit"
)

func rustFirstNamed(node transit.Node) transit.Node {
	for child := range node.NamedChildren() {
		if !rustComment(child.Kind()) {
			return child
		}
	}
	return transit.Node{}
}

func rustMatchArms(ctx context.Context, node transit.Node) int {
	body, ok := node.ChildByFieldName("body")
	if !ok {
		return 0
	}
	arms := 0
	for child := range body.NamedChildren() {
		if ctx.Err() != nil {
			return 0
		}
		if child.Kind() == "match_arm" {
			arms++
		}
	}
	return arms
}

func rustChainReceiver(node transit.Node) transit.Node {
	var field string
	switch node.Kind() {
	case "call_expression", "generic_function":
		field = "function"
	case "field_expression", "reference_expression", "type_cast_expression", "match_arm":
		field = "value"
	case "if_expression":
		field = "consequence"
	case "match_expression":
		field = "body"
	case "index_expression", "parenthesized_expression", "await_expression", "try_expression", "else_clause", "unsafe_block":
		return rustFirstNamed(node)
	case "break_expression":
		for child := range node.NamedChildren() {
			if child.Kind() != "label" && !rustComment(child.Kind()) {
				return child
			}
		}
		return transit.Node{}
	case "expression_statement":
		// Only a tail expression supplies the enclosing block's result.
		for child := range node.Children() {
			if child.Kind() == ";" {
				return transit.Node{}
			}
		}
		return rustFirstNamed(node)
	case "unary_expression":
		for child := range node.Children() {
			if child.Kind() == "*" {
				return rustFirstNamed(node)
			}
		}
		return transit.Node{}
	default:
		return transit.Node{}
	}
	receiver, _ := node.ChildByFieldName(field)
	return receiver
}

type rustBreakResult struct {
	chain int
	value bool
}

func rustBlockLabel(source string, node transit.Node) string {
	if label := rustFirstNamed(node); label != (transit.Node{}) && label.Kind() == "label" {
		return rustName(source, rustFirstNamed(label))
	}
	return ""
}

type rustBindingCount struct {
	count      int
	unresolved bool
}

func (bindings *rustBindingCount) add(other rustBindingCount) {
	bindings.count += other.count
	bindings.unresolved = bindings.unresolved || other.unresolved
}

func rustLocalBindings(ctx context.Context, source string, node transit.Node, scope *rustValueScope) rustBindingCount {
	var allowBare bool
	var explicitBinding bool
	switch node.Kind() {
	case "let_declaration":
		_, hasAlternative := node.ChildByFieldName("alternative")
		explicitBinding = rustFirstNamed(node).Kind() == "mutable_specifier"
		allowBare = !hasAlternative
	case "for_expression":
		allowBare = true
	case "let_condition":
	case "match_pattern":
		for child := range node.Children() {
			if !rustComment(child.Kind()) {
				return rustPatternBindings(ctx, source, child, scope, false)
			}
		}
		return rustBindingCount{}
	default:
		return rustBindingCount{}
	}
	if pattern, ok := node.ChildByFieldName("pattern"); ok {
		if explicitBinding && pattern.Kind() == "identifier" {
			return rustBindingCount{count: 1}
		}
		return rustPatternBindings(ctx, source, pattern, scope, allowBare)
	}
	return rustBindingCount{}
}

func rustPatternBindings(ctx context.Context, source string, pattern transit.Node, scope *rustValueScope, allowBare bool) rustBindingCount {
	if ctx.Err() != nil {
		return rustBindingCount{}
	}
	switch pattern.Kind() {
	case "identifier":
		switch scope.lookup(rustName(source, pattern)) {
		case rustUnitValue:
			return rustBindingCount{}
		case rustUnresolvedValue:
			return rustBindingCount{unresolved: true}
		}
		// A refutable pattern can use an unqualified constant or constructor instead of binding a name.
		if !allowBare {
			return rustBindingCount{unresolved: true}
		}
		return rustBindingCount{count: 1}
	case "ref_pattern", "mut_pattern":
		for child := range pattern.NamedChildren() {
			if child.Kind() != "mutable_specifier" && !rustComment(child.Kind()) {
				if child.Kind() == "identifier" {
					return rustBindingCount{count: 1}
				}
				return rustPatternBindings(ctx, source, child, scope, allowBare)
			}
		}
	case "captured_pattern":
		bindings := rustBindingCount{}
		pastBinding := false
		for child := range pattern.Children() {
			if rustComment(child.Kind()) {
				continue
			}
			if pastBinding {
				bindings.add(rustPatternBindings(ctx, source, child, scope, allowBare))
				return bindings
			}
			if child.Kind() == "identifier" {
				bindings.count = 1
			}
			pastBinding = child.Kind() == "@"
		}
	case "field_pattern":
		if child, ok := pattern.ChildByFieldName("pattern"); ok {
			return rustPatternBindings(ctx, source, child, scope, allowBare)
		}
		if name, ok := pattern.ChildByFieldName("name"); ok && name.Kind() == "shorthand_field_identifier" {
			return rustBindingCount{count: 1}
		}
	case "or_pattern":
		// All alternatives of a valid or-pattern introduce the same bindings.
		bindings := rustBindingCount{}
		for child := range pattern.NamedChildren() {
			alternative := rustPatternBindings(ctx, source, child, scope, allowBare)
			bindings.count = max(bindings.count, alternative.count)
			bindings.unresolved = bindings.unresolved || alternative.unresolved
		}
		return bindings
	case "tuple_pattern", "tuple_struct_pattern", "struct_pattern", "slice_pattern", "reference_pattern":
		bindings := rustBindingCount{}
		typ, hasType := pattern.ChildByFieldName("type")
		for child := range pattern.NamedChildren() {
			if !hasType || !child.Equal(typ) {
				bindings.add(rustPatternBindings(ctx, source, child, scope, allowBare))
			}
		}
		return bindings
	}
	return rustBindingCount{}
}
