package staticanalysis

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dobbo-ca/gositter"
)

type csharpStyleScope struct {
	inheritedMethods bool
	xunitImport      bool
	constant         bool
	field            bool
	readonly         bool
	skipNumbers      bool
	negatedLiteral   gositter.Node
}

func (m *csharpMetrics) collectCSharpStyle(node gositter.Node, scope csharpStyleScope, aliases *csharpAliases) csharpStyleScope {
	kind := node.Kind()
	switch kind {
	case "class_declaration", "struct_declaration", "record_declaration", "interface_declaration", "enum_declaration", "delegate_declaration":
		m.csharpStyleName(node.ChildByFieldName("name"), styleTypeName)
		scope.inheritedMethods = !csharpChild(node, "base_list").IsNull()
	case "method_declaration", "local_function_statement":
		name := node.ChildByFieldName("name")
		testConvention := kind == "method_declaration" && m.testPath && m.csharpXunitMethodName(node, name, scope.xunitImport, aliases)
		if !testConvention && !m.csharpRequiredMethodName(node, scope.inheritedMethods) {
			m.csharpStyleName(name, styleMethodName)
		}
	case "field_declaration", "local_declaration_statement":
		scope.field = kind == "field_declaration"
		scope.constant = m.csharpHasModifier(node, "const")
		scope.readonly = scope.field && m.csharpHasModifier(node, "readonly")
		scope.skipNumbers = scope.skipNumbers || scope.constant
	case "variable_declarator":
		nameKind := styleVariableName
		if scope.constant {
			nameKind = styleConstantName
		}
		if !scope.field || scope.constant {
			m.csharpStyleName(node.ChildByFieldName("name"), nameKind)
		}
		if scope.readonly && csharpReadonlyNumber(node) {
			scope.skipNumbers = true
		}
	case "tuple_pattern":
		for _, child := range node.NamedChildren(nil) {
			m.csharpStyleName(child, styleVariableName)
		}
	case "enum_member_declaration":
		m.csharpStyleName(node.ChildByFieldName("name"), styleConstantName)
		scope.skipNumbers = true
	case "parameter":
		m.csharpStyleName(node.ChildByFieldName("name"), styleVariableName)
		scope.skipNumbers = true
	case "catch_declaration", "declaration_expression":
		m.csharpStyleName(node.ChildByFieldName("name"), styleVariableName)
	case "foreach_statement":
		m.csharpStyleName(node.ChildByFieldName("left"), styleVariableName)
	case "attribute_list":
		scope.skipNumbers = true
	case "prefix_unary_expression":
		if !scope.skipNumbers && csharpKind(node.Child(0)) == "-" {
			operand := csharpStyleUnparen(csharpStyleOperand(node))
			if csharpStyleNumeric(csharpKind(operand)) {
				m.styles.addNumber(styleNumber{csharpStyleSpan(node), "-" + m.csharpStyleNumber(operand)})
				scope.negatedLiteral = operand
			}
		}
	default:
		if !scope.skipNumbers && csharpStyleNumeric(kind) && node != scope.negatedLiteral {
			m.styles.addNumber(styleNumber{csharpStyleSpan(node), m.csharpStyleNumber(node)})
		}
	}
	return scope
}

func (m *csharpMetrics) csharpXunitMethodName(node, name gositter.Node, imported bool, aliases *csharpAliases) bool {
	if csharpKind(name) != "identifier" || !csharpXunitNameShape(csharpStyleIdentifier(m.text(name))) {
		return false
	}
	for _, list := range node.NamedChildren(nil) {
		if list.Kind() != "attribute_list" {
			continue
		}
		if target := csharpChild(list, "attribute_target_specifier"); !target.IsNull() && m.codeName(target) != "method:" {
			continue
		}
		for _, attribute := range list.NamedChildren(nil) {
			if attribute.Kind() == "attribute" && csharpXunitAttribute(m.codeName(attribute.ChildByFieldName("name")), imported, aliases) {
				return true
			}
		}
	}
	return false
}

func csharpXunitAttribute(name string, imported bool, aliases *csharpAliases) bool {
	if qualified, ok := strings.CutPrefix(name, "global::Xunit."); ok {
		name = qualified
	} else if qualified, ok := strings.CutPrefix(name, "Xunit."); ok {
		if alias, _ := csharpAlias("Xunit", aliases); !alias.IsNull() {
			return false
		}
		name = qualified
	} else {
		if !imported {
			return false
		}
		if alias, _ := csharpAlias(name, aliases); !alias.IsNull() {
			return false
		}
		if !strings.HasSuffix(name, "Attribute") {
			if alias, _ := csharpAlias(name+"Attribute", aliases); !alias.IsNull() {
				return false
			}
		}
	}
	switch name {
	case "Fact", "FactAttribute", "Theory", "TheoryAttribute":
		return true
	default:
		return false
	}
}

func csharpXunitNameShape(name string) bool {
	if !strings.ContainsRune(name, '_') {
		return false
	}
	first := true
	for clause := range strings.SplitSeq(name, "_") {
		if clause == "" {
			return false
		}
		initial, _ := utf8.DecodeRuneInString(clause)
		if !unicode.IsUpper(initial) {
			if first || strings.IndexFunc(clause, func(r rune) bool { return !unicode.IsDigit(r) }) >= 0 {
				return false
			}
		} else if strings.IndexFunc(clause, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) >= 0 {
			return false
		}
		first = false
	}
	return true
}

func (m *csharpMetrics) csharpRequiredMethodName(node gositter.Node, inherited bool) bool {
	return m.csharpHasModifier(node, "override") || m.csharpHasModifier(node, "extern") ||
		!csharpChild(node, "explicit_interface_specifier").IsNull() || inherited && m.csharpHasModifier(node, "public")
}

func (m *csharpMetrics) csharpStyleName(node gositter.Node, kind styleNameKind) {
	if csharpKind(node) != "identifier" {
		return
	}
	name := csharpStyleIdentifier(m.text(node))
	if name != "" && name != "_" {
		m.styles.addName(styleName{csharpStyleSpan(node), name, kind})
	}
}

func csharpStyleIdentifier(spelling string) string {
	if !strings.ContainsRune(spelling, '\\') {
		return csharpBranchIdentifier(spelling)
	}
	var decoded strings.Builder
	for {
		plain, escape, found := strings.Cut(spelling, `\`)
		decoded.WriteString(plain)
		if !found {
			return csharpBranchIdentifier(decoded.String())
		}
		if escape == "" || escape[0] != 'u' && escape[0] != 'U' {
			return ""
		}
		char, consumed, ok := csharpStringEscape(escape)
		if !ok || !utf8.ValidRune(char) {
			return ""
		}
		decoded.WriteRune(char)
		spelling = escape[consumed:]
	}
}

func (m *csharpMetrics) csharpStyleComment(node gositter.Node) {
	m.styles.addComment(styleComment{span: csharpStyleSpan(node), documentation: managedDocumentation(m.text(node))})
}

func csharpStyleSpan(node gositter.Node) branchSpan {
	return branchSpan{int(node.StartByte()), int(node.EndByte())}
}

func csharpStyleNumeric(kind string) bool { return kind == "integer_literal" || kind == "real_literal" }

func csharpReadonlyNumber(declarator gositter.Node) bool {
	equals := false
	for _, child := range declarator.Children(nil) {
		if !equals {
			equals = child.Kind() == "="
		} else if !child.IsExtra() {
			value := csharpStyleUnparen(child)
			if csharpKind(value) == "prefix_unary_expression" {
				sign := csharpKind(value.Child(0))
				if sign == "-" || sign == "+" {
					value = csharpStyleUnparen(csharpStyleOperand(value))
				}
			}
			return csharpStyleNumeric(csharpKind(value))
		}
	}
	return false
}

func csharpStyleUnparen(node gositter.Node) gositter.Node {
	for csharpKind(node) == "parenthesized_expression" {
		node = csharpStyleOperand(node)
	}
	return node
}

func csharpStyleOperand(node gositter.Node) gositter.Node {
	var operand gositter.Node
	for _, child := range node.NamedChildren(nil) {
		if child.IsExtra() {
			continue
		}
		if !operand.IsNull() {
			return gositter.Node{}
		}
		operand = child
	}
	return operand
}

func (m *csharpMetrics) csharpStyleNumber(node gositter.Node) string {
	spelling := m.text(node)
	if node.Kind() == "integer_literal" {
		return strings.TrimRight(spelling, "uUlL")
	}
	return strings.TrimRight(spelling, "fFdDmM")
}
