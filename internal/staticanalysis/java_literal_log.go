package staticanalysis

import (
	"slices"
	"strings"

	"github.com/xo/transit"
)

func (m *javaScenarioMethod) logTargets(event, assertion transit.Node) []string {
	appender := m.appenderExpression(event, 0)
	if appender == "" {
		appender = m.callbackAppender(event, assertion)
	}
	if appender == "" {
		return nil
	}
	var targets []string
	targets = m.logAttachments(targets, appender, assertion.StartByte())
	for _, overloads := range m.methods {
		for _, member := range overloads {
			if !m.hasTestAnnotation(member, func(name string) bool { return name == "BeforeEach" || name == "BeforeAll" }) {
				continue
			}
			if setup, ok := m.method(member); ok && m.locals[appender] == (transit.Node{}) {
				targets = setup.logAttachments(targets, appender, setup.body.EndByte())
			}
		}
	}
	return targets
}

func (m *javaScenarioMethod) appenderExpression(node transit.Node, depth int) string {
	if depth == 16 || node == (transit.Node{}) || !m.take() {
		return ""
	}
	if local := m.findLocal(node); local != (transit.Node{}) {
		return m.appenderExpression(local, depth+1)
	}
	if node.Kind() == "field_access" && m.field(node, "field") == "list" {
		receiver := javaScenarioChild(node, "object")
		typ := m.valueType(receiver)
		if shortJavaName(typeWithoutArguments(typ)) == "ListAppender" {
			return m.text(receiver)
		}
	}
	call := m.invocation(node)
	if call.name == "" {
		return ""
	}
	if call.receiver != (transit.Node{}) && call.receiver.Kind() != "this" {
		return m.appenderExpression(call.receiver, depth+1)
	}
	helper := m.methods[call.name]
	if len(helper) != 1 || len(javaScenarioChildren(call.args)) != 0 ||
		len(javaScenarioChildren(javaScenarioChild(helper[0], "parameters"))) != 0 {
		return ""
	}
	method, ok := m.method(helper[0])
	if !ok {
		return ""
	}
	statements := javaScenarioChildren(method.body)
	if len(statements) == 0 || statements[len(statements)-1].Kind() != "return_statement" {
		return ""
	}
	if values := javaScenarioChildren(statements[len(statements)-1]); len(values) == 1 {
		return method.appenderExpression(values[0], depth+1)
	}
	return ""
}

func (m *javaScenarioMethod) callbackAppender(event, assertion transit.Node) string {
	for node, ok := assertion.Parent(); ok && node != m.body; node, ok = node.Parent() {
		if node.Kind() != "lambda_expression" {
			continue
		}
		params := javaScenarioNestedParameters(node)
		if len(params) != 1 || !javaScenarioIdentifier(m.javaLiteralSyntax, event, m.text(params[0])) {
			return ""
		}
		args, _ := node.Parent()
		callback, _ := args.Parent()
		call := m.invocation(callback)
		if call.name != "satisfies" || !javaScenarioEqual(call.argument(0), node) {
			return ""
		}
		root := javaScenarioNamedCall(m.chain(call.receiver), "assertThat")
		return m.appenderExpression(root.argument(0), 0)
	}
	return ""
}

func (m *javaScenarioMethod) logAttachments(targets []string, appender string, before int) []string {
	for _, node := range m.calls {
		if node.EndByte() >= before {
			continue
		}
		call := m.invocation(node)
		if call.name != "addAppender" || !javaScenarioIdentifier(m.javaLiteralSyntax, call.argument(0), appender) {
			continue
		}
		logger := m.findLocal(call.receiver)
		if logger == (transit.Node{}) && m.locals[m.text(call.receiver)] == (transit.Node{}) {
			logger = javaScenarioChild(m.members[m.text(call.receiver)], "value")
		}
		factory := m.invocation(javaUnwrapValue(logger))
		if factory.name == "getLogger" && m.text(factory.receiver) == "LoggerFactory" && javaLiteralKind(factory.argument(0)) == "class_literal" {
			class := strings.TrimSuffix(m.text(factory.argument(0)), ".class")
			targets = append(targets, class)
		}
	}
	return targets
}

func (m *javaScenarioMethod) logReceiverMatches(targets []string, receiver transit.Node) bool {
	typ := m.valueType(receiver)
	return typ != "" && slices.Contains(targets, typ)
}

func (m *javaScenarioMethod) valueType(node transit.Node) string {
	node = javaUnwrapValue(node)
	switch javaLiteralKind(node) {
	case "object_creation_expression":
		return m.field(node, "type")
	case "method_invocation":
		call := m.invocation(node)
		if call.receiver == (transit.Node{}) || call.receiver.Kind() == "this" {
			methods := m.methods[call.name]
			if len(methods) == 1 {
				return m.field(methods[0], "type")
			}
		}
	case "identifier":
		name := m.text(node)
		if local := m.locals[name]; m.findLocal(node) != (transit.Node{}) {
			parent, _ := local.Parent()
			if typ := m.field(parent, "type"); typ != "var" {
				return typ
			}
			return m.valueType(javaScenarioChild(local, "value"))
		}
		if m.locals[name] == (transit.Node{}) && !m.writes[name] {
			for _, param := range m.parameters() {
				if m.field(param, "name") == name {
					return m.field(param, "type")
				}
			}
			if member := m.members[name]; member != (transit.Node{}) {
				parent, _ := member.Parent()
				return m.field(parent, "type")
			}
		}
	}
	return ""
}

func typeWithoutArguments(typ string) string {
	name, _, _ := strings.Cut(typ, "<")
	return name
}

func javaUnwrapValue(node transit.Node) transit.Node {
	for node != (transit.Node{}) {
		switch node.Kind() {
		case "cast_expression":
			node = javaScenarioChild(node, "value")
		case "parenthesized_expression":
			children := javaScenarioChildren(node)
			if len(children) != 1 {
				return transit.Node{}
			}
			node = children[0]
		default:
			return node
		}
	}
	return node
}
