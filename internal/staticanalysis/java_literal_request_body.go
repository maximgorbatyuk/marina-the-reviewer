package staticanalysis

import (
	"strings"

	"github.com/xo/transit"
)

func (m *javaScenarioMethod) bodyParameter(slot int) transit.Node {
	params := m.parameters()
	if slot >= len(params) || !javaScenarioStringType(m.field(params[slot], "type")) {
		return transit.Node{}
	}
	name := m.field(params[slot], "name")
	if name == "" || m.writes[name] || m.locals[name] != (transit.Node{}) {
		return transit.Node{}
	}
	if value := m.soleReturn(m.body); value != (transit.Node{}) {
		return m.directBodyParameter(value, name)
	}
	return m.objectBodyParameter(name)
}

func (m *javaScenarioMethod) directBodyParameter(value transit.Node, name string) transit.Node {
	if javaScenarioIdentifier(m.javaLiteralSyntax, value, name) {
		return value
	}
	call := m.invocation(value)
	format, ok := m.stringValue(call.receiver)
	args := javaScenarioChildren(call.args)
	if call.name != "formatted" || !ok {
		return transit.Node{}
	}
	specifiers := javaScenarioFormatSpecifiers(format)
	if len(specifiers) != len(args) {
		return transit.Node{}
	}
	for i, arg := range args {
		if javaScenarioIdentifier(m.javaLiteralSyntax, arg, name) {
			if specifiers[i] != 's' {
				return transit.Node{}
			}
			value = arg
		}
	}
	if javaScenarioIdentifier(m.javaLiteralSyntax, value, name) {
		return value
	}
	return transit.Node{}
}

func javaScenarioFormatSpecifiers(format string) []byte {
	var specifiers []byte
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			continue
		}
		i++
		if i >= len(format) {
			return nil
		}
		switch format[i] {
		case '%', 'n':
		case 's', 'd', 'b':
			specifiers = append(specifiers, format[i])
		default:
			return nil
		}
	}
	return specifiers
}

func (m *javaScenarioMethod) objectBodyParameter(parameter string) transit.Node {
	statements := javaScenarioChildren(m.body)
	if len(statements) < 2 || statements[0].Kind() != "local_variable_declaration" ||
		statements[len(statements)-1].Kind() != "return_statement" {
		return transit.Node{}
	}
	parts := javaScenarioChildren(statements[len(statements)-1])
	if len(parts) != 1 {
		return transit.Node{}
	}
	result := m.invocation(parts[0])
	if result.name != "toString" || len(javaScenarioChildren(result.args)) != 0 {
		return transit.Node{}
	}
	origin := m.findLocal(result.receiver)
	chain := m.chain(origin)
	if len(chain) == 0 || chain[len(chain)-1].name != "createObjectNode" || !javaScenarioContains(statements[0], origin) {
		return transit.Node{}
	}
	var writes []javaLiteralCall
	writes = append(writes, chain[:len(chain)-1]...)
	for _, statement := range statements[1 : len(statements)-1] {
		call, ok := m.bodyWrite(statement, m.text(result.receiver), parameter)
		if !ok {
			return transit.Node{}
		}
		writes = append(writes, call)
	}
	var transferred transit.Node
	keys := map[string]bool{}
	for _, call := range writes {
		key, ok := m.stringValue(call.argument(0))
		if call.name != "put" || len(javaScenarioChildren(call.args)) != 2 || !ok || keys[key] {
			return transit.Node{}
		}
		keys[key] = true
		value := call.argument(1)
		if javaScenarioIdentifier(m.javaLiteralSyntax, value, parameter) {
			transferred = value
		} else if javaLiteralKind(value) != "identifier" && !strings.HasSuffix(javaLiteralKind(value), "_literal") {
			return transit.Node{}
		}
	}
	return transferred
}

func (m *javaScenarioMethod) bodyWrite(statement transit.Node, receiver, parameter string) (javaLiteralCall, bool) {
	if statement.Kind() == "if_statement" {
		if javaScenarioChild(statement, "alternative") != (transit.Node{}) ||
			!m.notNullCheck(javaScenarioChild(statement, "condition"), parameter) {
			return javaLiteralCall{}, false
		}
		statement = javaScenarioChild(statement, "consequence")
		if statement.Kind() == "block" {
			parts := javaScenarioChildren(statement)
			if len(parts) != 1 {
				return javaLiteralCall{}, false
			}
			statement = parts[0]
		}
	}
	children := javaScenarioChildren(statement)
	if javaLiteralKind(statement) != "expression_statement" || len(children) != 1 {
		return javaLiteralCall{}, false
	}
	call := m.invocation(children[0])
	return call, javaScenarioIdentifier(m.javaLiteralSyntax, call.receiver, receiver)
}

func (m *javaScenarioMethod) notNullCheck(condition transit.Node, parameter string) bool {
	for javaLiteralKind(condition) == "parenthesized_expression" {
		terms := javaScenarioChildren(condition)
		if len(terms) != 1 {
			return false
		}
		condition = terms[0]
	}
	if javaLiteralKind(condition) != "binary_expression" || m.field(condition, "operator") != "!=" {
		return false
	}
	left, right := javaScenarioChild(condition, "left"), javaScenarioChild(condition, "right")
	return javaScenarioIdentifier(m.javaLiteralSyntax, left, parameter) && javaLiteralKind(right) == "null_literal" ||
		javaLiteralKind(left) == "null_literal" && javaScenarioIdentifier(m.javaLiteralSyntax, right, parameter)
}
