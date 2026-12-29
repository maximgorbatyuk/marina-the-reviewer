package staticanalysis

import (
	"context"
	"strconv"
	"strings"

	"github.com/xo/transit"
)

type javaStyleScope struct {
	inheritedMethods bool
	constantName     bool
	finalInitializer bool
	skipNumbers      bool
	negatedLiteral   transit.Node
}

func (scope javaStyleScope) enter(ctx context.Context, styles *styleEvidence, input javaLexicalInput, node transit.Node) javaStyleScope {
	kind := node.Kind()
	switch kind {
	case "line_comment", "block_comment":
		text := node.Text(input.data)
		styles.addComment(styleComment{span: javaStyleSpan(input, node), documentation: managedDocumentation(text), text: text})
	case "class_declaration", "interface_declaration", "record_declaration", "enum_declaration", "annotation_type_declaration":
		javaStyleName(styles, input, node, styleTypeName)
		scope.inheritedMethods = javaStyleBaseType(node)
	case "method_declaration":
		if !javaRequiredMethodName(node, input.data, scope.inheritedMethods) {
			javaStyleName(styles, input, node, styleMethodName)
		}
	case "constant_declaration", "field_declaration", "local_variable_declaration":
		modifiers := javaStyleModifiers(node, input.data)
		scope.constantName = kind == "constant_declaration" || kind == "field_declaration" && modifiers.static && modifiers.final
		scope.finalInitializer = modifiers.final
	case "variable_declarator":
		nameKind := styleVariableName
		value, present := node.ChildByFieldName("value")
		manifest := present && (scope.constantName || scope.finalInitializer) && javaStyleConstant(ctx, value)
		if manifest {
			scope.skipNumbers = true
			if scope.constantName {
				nameKind = styleConstantName
			}
		}
		if manifest || !scope.constantName {
			javaStyleName(styles, input, node, nameKind)
		}
		scope.constantName, scope.finalInitializer = false, false
	case "enum_constant":
		javaStyleName(styles, input, node, styleConstantName)
		scope.skipNumbers = true
	case "formal_parameter", "enhanced_for_statement", "catch_formal_parameter", "resource", "instanceof_expression", "type_pattern":
		javaStyleName(styles, input, node, styleVariableName)
	case "annotation", "marker_annotation", "annotation_type_element_declaration":
		scope.skipNumbers = true
	case "unary_expression":
		if !scope.skipNumbers {
			operator, hasOperator := node.ChildByFieldName("operator")
			operand, _ := node.ChildByFieldName("operand")
			operand = styleTransitUnparen(operand)
			if hasOperator && operator.Kind() == "-" && operand != (transit.Node{}) && javaStyleNumeric(operand.Kind()) {
				styles.addNumber(styleNumber{javaStyleSpan(input, node), javaStyleNumber(input, operand, true)})
				scope.negatedLiteral = operand
			}
		}
	default:
		if !scope.skipNumbers && javaStyleNumeric(kind) && !node.Equal(scope.negatedLiteral) {
			styles.addNumber(styleNumber{javaStyleSpan(input, node), javaStyleNumber(input, node, false)})
		}
	}
	return scope
}

func managedDocumentation(text string) bool {
	return strings.HasPrefix(text, "///") || strings.HasPrefix(text, "/**")
}

func javaStyleName(styles *styleEvidence, input javaLexicalInput, node transit.Node, kind styleNameKind) {
	if name, ok := node.ChildByFieldName("name"); ok && name.Kind() == "identifier" && name.Text(input.data) != "_" {
		styles.addName(styleName{javaStyleSpan(input, name), name.Text(input.data), kind})
	}
}

func javaStyleSpan(input javaLexicalInput, node transit.Node) branchSpan {
	return branchSpan{input.originalOffset(node.StartByte()), input.originalOffset(node.EndByte())}
}

func javaStyleBaseType(node transit.Node) bool {
	for child := range node.NamedChildren() {
		switch child.Kind() {
		case "superclass", "super_interfaces", "extends_interfaces":
			return true
		}
	}
	return false
}

type javaStyleModifierSet struct {
	private, static, final, native, override bool
}

func javaStyleModifiers(node transit.Node, source []byte) (result javaStyleModifierSet) {
	for modifiers := range node.NamedChildren() {
		if modifiers.Kind() != "modifiers" {
			continue
		}
		for modifier := range modifiers.Children() {
			switch modifier.Kind() {
			case "private":
				result.private = true
			case "static":
				result.static = true
			case "final":
				result.final = true
			case "native":
				result.native = true
			case "annotation", "marker_annotation":
				if name, ok := modifier.ChildByFieldName("name"); ok {
					spelling := name.Text(source)
					result.override = result.override || spelling == "Override" || strings.HasSuffix(spelling, ".Override")
				}
			}
		}
		break
	}
	return result
}

func javaRequiredMethodName(node transit.Node, source []byte, inherited bool) bool {
	modifiers := javaStyleModifiers(node, source)
	return modifiers.native || modifiers.override || inherited && !modifiers.private && !modifiers.static
}

func javaStyleNumeric(kind string) bool {
	switch kind {
	case "decimal_integer_literal", "hex_integer_literal", "octal_integer_literal", "binary_integer_literal",
		"decimal_floating_point_literal", "hex_floating_point_literal":
		return true
	default:
		return false
	}
}

func javaStyleNumber(input javaLexicalInput, node transit.Node, negative bool) string {
	spelling := node.Text(input.data)
	switch node.Kind() {
	case "decimal_floating_point_literal", "hex_floating_point_literal":
		spelling = strings.TrimRight(spelling, "fFdD")
	case "decimal_integer_literal":
		spelling = strings.TrimRight(spelling, "lL")
	default:
		untyped := strings.TrimRight(spelling, "lL")
		bits := 32
		if untyped != spelling {
			bits = 64
		}
		spelling = untyped
		// Java's nondecimal integer literals carry a signed 32-bit or 64-bit bit pattern.
		if value, err := strconv.ParseUint(spelling, 0, bits); err == nil {
			if bits == 32 {
				signed := int32(value)
				if negative {
					signed = -signed
				}
				return strconv.FormatInt(int64(signed), 10)
			}
			signed := int64(value)
			if negative {
				signed = -signed
			}
			return strconv.FormatInt(signed, 10)
		}
		if node.Kind() == "octal_integer_literal" {
			spelling = "0o" + strings.TrimPrefix(spelling, "0")
		}
	}
	if negative {
		return "-" + spelling
	}
	return spelling
}

func javaStyleConstant(ctx context.Context, node transit.Node) bool {
	if ctx.Err() != nil {
		return false
	}
	if javaStyleNumeric(node.Kind()) {
		return true
	}
	switch node.Kind() {
	case "character_literal", "string_literal",
		"true", "false", "integral_type", "floating_point_type", "boolean_type", "type_identifier", "identifier":
		return true
	case "binary_expression", "unary_expression", "parenthesized_expression", "ternary_expression", "cast_expression", "field_access":
		for child := range node.NamedChildren() {
			if !javaComment(child.Kind()) && !javaStyleConstant(ctx, child) {
				return false
			}
		}
		return true
	default:
		return false
	}
}
