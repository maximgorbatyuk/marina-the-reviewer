package staticanalysis

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xo/transit"
)

func webLocalBindings(ctx context.Context, input []byte, node transit.Node, parent string, functionBindings map[string]struct{}) int {
	var pattern transit.Node
	var functionScoped bool
	switch node.Kind() {
	case "variable_declarator":
		pattern, _ = node.ChildByFieldName("name")
		functionScoped = parent == "variable_declaration"
	case "for_in_statement":
		kind, declared := node.ChildByFieldName("kind")
		if !declared {
			return 0
		}
		pattern, _ = node.ChildByFieldName("left")
		functionScoped = kind.Kind() == "var"
	case "catch_clause":
		pattern, _ = node.ChildByFieldName("parameter")
	default:
		return 0
	}
	if pattern == (transit.Node{}) {
		return 0
	}
	count := 0
	webBoundNames(ctx, input, pattern, func(name string) {
		if functionScoped {
			if _, exists := functionBindings[name]; exists {
				return
			}
			functionBindings[name] = struct{}{}
		}
		count++
	})
	return count
}

func webBoundNames(ctx context.Context, input []byte, node transit.Node, visit func(string)) {
	if ctx.Err() != nil {
		return
	}
	var field string
	switch node.Kind() {
	case "identifier", "shorthand_property_identifier_pattern":
		visit(webIdentifierText(node.Text(input)))
	case "array_pattern", "object_pattern", "rest_pattern":
		for child := range node.NamedChildren() {
			webBoundNames(ctx, input, child, visit)
		}
	case "assignment_pattern", "object_assignment_pattern":
		field = "left"
	case "pair_pattern":
		field = "value"
	case "required_parameter", "optional_parameter":
		field = "pattern"
	}
	if field != "" {
		if child, ok := node.ChildByFieldName(field); ok {
			webBoundNames(ctx, input, child, visit)
		}
	}
}

func webIdentifierText(raw string) string {
	// Var redeclarations can spell the same binding using Unicode escapes.
	if !strings.Contains(raw, `\`) {
		return raw
	}
	var decoded strings.Builder
	for remaining := raw; ; {
		prefix, escaped, more := strings.Cut(remaining, `\`)
		decoded.WriteString(prefix)
		if !more {
			return decoded.String()
		}
		escaped, ok := strings.CutPrefix(escaped, "u")
		if !ok {
			return raw
		}
		var hex string
		if digits, braced := strings.CutPrefix(escaped, "{"); braced {
			hex, remaining, ok = strings.Cut(digits, "}")
			if !ok {
				return raw
			}
		} else if len(escaped) >= 4 {
			hex, remaining = escaped[:4], escaped[4:]
		} else {
			return raw
		}
		value, err := strconv.ParseUint(hex, 16, 32)
		if err != nil || !utf8.ValidRune(rune(value)) {
			return raw
		}
		decoded.WriteRune(rune(value))
	}
}

func webSwitchCases(ctx context.Context, node transit.Node) int {
	body, ok := node.ChildByFieldName("body")
	if !ok {
		return 0
	}
	count, pending := 0, false
	for clause := range body.NamedChildren() {
		if ctx.Err() != nil {
			return 0
		}
		if clause.Kind() != "switch_case" && clause.Kind() != "switch_default" {
			continue
		}
		pending = pending || clause.Kind() == "switch_case"
		for statement := range clause.ChildrenByFieldName("body") {
			if statement.Kind() == "empty_statement" || webTrivia(statement.Kind()) {
				continue
			}
			count++
			pending = false
			break
		}
	}
	if pending {
		count++
	}
	return count
}

func webChainReceivers(node transit.Node) (transit.Node, transit.Node) {
	var field, alternative string
	switch node.Kind() {
	case "call_expression":
		field = "function"
	case "new_expression":
		field = "constructor"
	case "member_expression", "subscript_expression":
		field = "object"
	case "ternary_expression":
		field, alternative = "consequence", "alternative"
	case "binary_expression":
		if operator, ok := node.ChildByFieldName("operator"); ok {
			switch operator.Kind() {
			case "??", "||", "&&":
				field, alternative = "left", "right"
			}
		}
	case "parenthesized_expression", "as_expression", "satisfies_expression", "non_null_expression", "type_assertion", "instantiation_expression":
		for child := range node.NamedChildren() {
			if !webTrivia(child.Kind()) && child.Kind() != "type_arguments" {
				return child, transit.Node{}
			}
		}
	}
	if field == "" {
		return transit.Node{}, transit.Node{}
	}
	child, _ := node.ChildByFieldName(field)
	var other transit.Node
	if alternative != "" {
		other, _ = node.ChildByFieldName(alternative)
	}
	return child, other
}
