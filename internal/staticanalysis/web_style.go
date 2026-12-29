package staticanalysis

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xo/transit"
)

type webStyleScope struct {
	ambient, contract, constant, nonExecutable bool
	negatedLiteral                             transit.Node
}

func (scope webStyleScope) enter(input []byte, evidence *styleEvidence, node, parent transit.Node) webStyleScope {
	switch node.Kind() {
	case "comment":
		text := input[node.StartByte():node.EndByte()]
		isDoc := bytes.HasPrefix(text, []byte("/**")) || bytes.HasPrefix(text, []byte("///"))
		evidence.addComment(styleComment{span: webBranchSpan(node), documentation: isDoc})
	case "ambient_declaration":
		scope.ambient = true
	case "class", "class_declaration", "abstract_class_declaration":
		scope.contract = webHasDirectChild(node, "class_heritage") || webHasDirectChild(node, "decorator")
		scope.addNamedField(input, evidence, node, "name", styleTypeName)
	case "interface_declaration", "type_alias_declaration", "enum_declaration":
		scope.addNamedField(input, evidence, node, "name", styleTypeName)
		scope.nonExecutable = true
	case "function_declaration", "generator_function_declaration":
		name, _ := node.ChildByFieldName("name")
		scope.addName(input, evidence, name, webStyleCallableName(input, name))
	case "method_definition":
		name, _ := node.ChildByFieldName("name")
		if parent.Kind() == "class_body" && !webStyleExternalName(input, node, name) && (!scope.contract || name.Kind() == "private_property_identifier") {
			scope.addName(input, evidence, name, styleMethodName)
		}
	case "field_definition", "public_field_definition":
		name, _ := node.ChildByFieldName("property")
		if name == (transit.Node{}) {
			name, _ = node.ChildByFieldName("name")
		}
		if name != (transit.Node{}) && name.Kind() == "private_property_identifier" {
			scope.addName(input, evidence, name, styleVariableName)
		}
		if webHasDirectChild(node, "readonly") {
			value, _ := node.ChildByFieldName("value")
			budget := 64
			scope.constant = scope.constant || webStyleConstant(value, &budget)
		}
	case "variable_declarator":
		kind := styleVariableName
		name, _ := node.ChildByFieldName("name")
		if value, ok := node.ChildByFieldName("value"); ok {
			budget := 64
			switch {
			case webFunction(value.Kind()):
				kind = webStyleCallableName(input, name)
			case value.Kind() == "class":
				kind = styleTypeName
			case webHasDirectChild(parent, "const") && webStyleConstant(value, &budget):
				scope.constant = true
				kind = styleConstantName
			}
		}
		scope.addBinding(input, evidence, name, kind)
	case "required_parameter", "optional_parameter":
		scope.addNamedField(input, evidence, node, "pattern", styleVariableName)
	case "identifier":
		if parent.Kind() == "formal_parameters" {
			scope.addName(input, evidence, node, styleVariableName)
		}
	case "rest_pattern", "assignment_pattern", "object_pattern", "array_pattern":
		if parent.Kind() == "formal_parameters" {
			scope.addBinding(input, evidence, node, styleVariableName)
		}
	case "type_annotation", "type_arguments", "literal_type", "import_statement", "decorator":
		scope.nonExecutable = true
	case "unary_expression", "parenthesized_expression":
		scope.nonExecutable = scope.nonExecutable || webStyleIsNumberKey(node, parent)
		if node.Kind() == "unary_expression" && !scope.ambient && !scope.constant && !scope.nonExecutable {
			operator, ok := node.ChildByFieldName("operator")
			operand, _ := node.ChildByFieldName("argument")
			operand = styleTransitUnparen(operand)
			if ok && operator.Kind() == "-" && operand != (transit.Node{}) && operand.Kind() == "number" {
				addWebStyleNumber(input, evidence, operand, webBranchSpan(node), true)
				scope.negatedLiteral = operand
			}
		}
	case "number":
		if !scope.ambient && !scope.constant && !scope.nonExecutable && !webStyleIsNumberKey(node, parent) &&
			!node.Equal(scope.negatedLiteral) {
			addWebStyleNumber(input, evidence, node, webBranchSpan(node), false)
		}
	}
	return scope
}

func webStyleCallableName(input []byte, name transit.Node) styleNameKind {
	if name != (transit.Node{}) && name.Kind() == "identifier" && name.EndByte()-name.StartByte() <= 256 {
		first, _ := utf8.DecodeRuneInString(webIdentifierText(name.Text(input)))
		// Standalone functions can be constructors or JSX components.
		if unicode.IsUpper(first) {
			return styleTypeName
		}
	}
	return styleMethodName
}

func webStyleExternalName(input []byte, node, name transit.Node) bool {
	if name == (transit.Node{}) || name.EndByte()-name.StartByte() > 256 ||
		webHasDirectChild(node, "get") || webHasDirectChild(node, "set") || webHasDirectChild(node, "override_modifier") ||
		webHasDirectChild(node, "decorator") {
		return true
	}
	// Accessor, constructor, and computed names can implement external protocols.
	nameText := webIdentifierText(name.Text(input))
	return nameText == "constructor" || nameText == "toString" || nameText == "toJSON" ||
		nameText == "valueOf" || nameText == "hasOwnProperty"
}

func (scope webStyleScope) addNamedField(input []byte, evidence *styleEvidence, node transit.Node, field string, kind styleNameKind) {
	if name, ok := node.ChildByFieldName(field); ok {
		scope.addName(input, evidence, name, kind)
	}
}

func (scope webStyleScope) addName(input []byte, evidence *styleEvidence, node transit.Node, kind styleNameKind) {
	if scope.ambient || scope.nonExecutable || node == (transit.Node{}) {
		return
	}
	switch node.Kind() {
	case "identifier", "type_identifier", "property_identifier", "private_property_identifier":
	default:
		return
	}
	span := webBranchSpan(node)
	if span.end-span.start > 256 {
		evidence.limit(NamingConvention)
		return
	}
	name := webIdentifierText(node.Text(input))
	if node.Kind() == "private_property_identifier" {
		name = strings.TrimPrefix(name, "#")
		span.start++
	}
	evidence.addName(styleName{span: span, name: name, kind: kind})
}

func (scope webStyleScope) addBinding(input []byte, evidence *styleEvidence, node transit.Node, kind styleNameKind) {
	if node == (transit.Node{}) || scope.ambient || scope.nonExecutable {
		return
	}
	if len(evidence.names) >= maxStyleFactsPerFile {
		evidence.limit(NamingConvention)
		return
	}
	switch node.Kind() {
	case "array_pattern", "object_pattern", "rest_pattern":
		for child := range node.NamedChildren() {
			scope.addBinding(input, evidence, child, kind)
		}
	case "assignment_pattern", "object_assignment_pattern":
		if binding, ok := node.ChildByFieldName("left"); ok {
			scope.addBinding(input, evidence, binding, kind)
		}
	case "pair_pattern":
		if binding, ok := node.ChildByFieldName("value"); ok {
			scope.addBinding(input, evidence, binding, kind)
		}
	default:
		scope.addName(input, evidence, node, kind)
	}
}

func webStyleConstant(node transit.Node, budget *int) bool {
	if node == (transit.Node{}) || *budget == 0 {
		return false
	}
	*budget--
	switch node.Kind() {
	case "string", "number", "true", "false", "null", "regex":
		return true
	case "template_string":
		return !webHasDirectChild(node, "template_substitution")
	case "unary_expression":
		if operator, ok := node.ChildByFieldName("operator"); ok {
			switch operator.Kind() {
			case "-", "+", "!", "~":
				argument, _ := node.ChildByFieldName("argument")
				return webStyleConstant(argument, budget)
			}
		}
	case "binary_expression":
		left, _ := node.ChildByFieldName("left")
		right, _ := node.ChildByFieldName("right")
		return webStyleConstant(left, budget) && webStyleConstant(right, budget)
	case "parenthesized_expression", "as_expression", "satisfies_expression":
		value, _ := webFirstTypeChild(node)
		return webStyleConstant(value, budget)
	case "array", "object":
		for child := range node.NamedChildren() {
			if !webTrivia(child.Kind()) && !webStyleConstant(child, budget) {
				return false
			}
		}
		return true
	case "pair":
		key, _ := node.ChildByFieldName("key")
		value, _ := node.ChildByFieldName("value")
		return key != (transit.Node{}) && key.Kind() != "computed_property_name" && webStyleConstant(value, budget)
	}
	return false
}

func webStyleIsNumberKey(node, parent transit.Node) bool {
	var field string
	switch parent.Kind() {
	case "switch_case":
		field = "value"
	case "pair":
		field = "key"
	case "method_definition":
		field = "name"
	case "field_definition", "public_field_definition":
		field = "property"
	default:
		return false
	}
	key, ok := parent.ChildByFieldName(field)
	return ok && key.Equal(node)
}

func addWebStyleNumber(input []byte, evidence *styleEvidence, node transit.Node, span branchSpan, negative bool) {
	if span.end-span.start > 256 {
		evidence.limit(MagicNumber)
		return
	}
	value := strings.TrimSuffix(node.Text(input), "n")
	if negative {
		value = "-" + value
	}
	evidence.addNumber(styleNumber{span: span, value: value})
}
