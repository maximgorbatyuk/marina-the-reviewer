package staticanalysis

import (
	"context"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

type webProxyMock struct{ module, setup string }

func webProxyMocks(ctx context.Context, root transit.Node, source []byte, tokens []metricToken) map[int]webProxyMock {
	mocks := map[int]webProxyMock{}
	builder := branchBuilder{ctx: ctx, source: string(source), tokens: tokens}
	for statement := range root.NamedChildren() {
		if ctx.Err() != nil || builder.limited {
			break
		}
		if statement.Kind() != "expression_statement" {
			continue
		}
		call, _ := webFirstTypeChild(statement)
		if syntaxNodeKind(call) != "call_expression" || !webJestMockCall(call, source) {
			continue
		}
		arguments, _ := call.ChildByFieldName("arguments")
		values := webExpressionChildren(arguments)
		if len(values) < 2 || values[0].Kind() != "string" || values[1].Kind() != "arrow_function" {
			continue
		}
		parameters, _ := values[1].ChildByFieldName("parameters")
		body, _ := values[1].ChildByFieldName("body")
		if syntaxNodeKind(parameters) != "formal_parameters" || len(webExpressionChildren(parameters)) != 0 {
			continue
		}
		proxy := webUnwrapValue(body)
		trap := webProxyFallbackTrap(proxy, source)
		if trap != (transit.Node{}) {
			raw := values[0].Text(source)
			if len(raw) < 2 {
				continue
			}
			module, decoded := webDuplicateStringValue(raw[1:len(raw)-1], false, false)
			setup := builder.key(webBranchSpan(proxy))
			if decoded && module != "" && setup != "" {
				mocks[trap.StartByte()] = webProxyMock{module: review.Hash(module), setup: setup}
			}
		}
	}
	return mocks
}

func webJestMockCall(call transit.Node, source []byte) bool {
	target, _ := call.ChildByFieldName("function")
	if syntaxNodeKind(target) != "member_expression" {
		return false
	}
	receiver, _ := target.ChildByFieldName("object")
	method, _ := target.ChildByFieldName("property")
	return syntaxNodeKind(receiver) == "identifier" && receiver.Text(source) == "jest" &&
		syntaxNodeKind(method) == "property_identifier" && method.Text(source) == "mock"
}

func webProxyFallbackTrap(node transit.Node, source []byte) transit.Node {
	if syntaxNodeKind(node) != "new_expression" {
		return transit.Node{}
	}
	constructor, _ := node.ChildByFieldName("constructor")
	if syntaxNodeKind(constructor) != "identifier" || constructor.Text(source) != "Proxy" {
		return transit.Node{}
	}
	arguments, _ := node.ChildByFieldName("arguments")
	values := webExpressionChildren(arguments)
	if len(values) != 2 || !webPlainProxyTarget(values[0]) || values[1].Kind() != "object" {
		return transit.Node{}
	}
	traps := webExpressionChildren(values[1])
	if len(traps) != 1 || traps[0].Kind() != "pair" {
		return transit.Node{}
	}
	name, _ := traps[0].ChildByFieldName("key")
	trap, _ := traps[0].ChildByFieldName("value")
	if syntaxNodeKind(name) != "property_identifier" || name.Text(source) != "get" || syntaxNodeKind(trap) != "arrow_function" ||
		!webProxyReturnsFallback(trap, source) {
		return transit.Node{}
	}
	return trap
}

func webPlainProxyTarget(node transit.Node) bool {
	if node.Kind() != "object" {
		return false
	}
	for _, property := range webExpressionChildren(node) {
		key, _ := property.ChildByFieldName("key")
		value, _ := property.ChildByFieldName("value")
		if property.Kind() != "pair" || syntaxNodeKind(key) != "property_identifier" {
			return false
		}
		switch syntaxNodeKind(value) {
		case "true", "false", "null", "number", "string":
		default:
			return false
		}
	}
	return true
}

func webProxyReturnsFallback(trap transit.Node, source []byte) bool {
	parameters, _ := trap.ChildByFieldName("parameters")
	names := webExpressionChildren(parameters)
	if len(names) != 2 {
		return false
	}
	objectName, keyName := webParameterName(source, names[0]), webParameterName(source, names[1])
	if objectName == "" || keyName == "" || objectName == keyName {
		return false
	}
	body, _ := trap.ChildByFieldName("body")
	body = webUnwrapValue(body)
	if syntaxNodeKind(body) != "binary_expression" {
		return false
	}
	operator, _ := body.ChildByFieldName("operator")
	left, _ := body.ChildByFieldName("left")
	right, _ := body.ChildByFieldName("right")
	if syntaxNodeKind(operator) != "??" || syntaxNodeKind(left) != "subscript_expression" {
		return false
	}
	target, _ := left.ChildByFieldName("object")
	key, _ := left.ChildByFieldName("index")
	if syntaxNodeKind(target) != "identifier" || target.Text(source) != objectName || syntaxNodeKind(key) != "identifier" || key.Text(source) != keyName {
		return false
	}
	fallback := webUnwrapValue(right)
	if syntaxNodeKind(fallback) != "arrow_function" {
		return false
	}
	fallbackParameters, _ := fallback.ChildByFieldName("parameters")
	fallbackBody, _ := fallback.ChildByFieldName("body")
	return syntaxNodeKind(fallbackParameters) == "formal_parameters" &&
		len(webExpressionChildren(fallbackParameters)) == 0 && syntaxNodeKind(webUnwrapValue(fallbackBody)) == "null"
}

func webExpressionChildren(node transit.Node) []transit.Node {
	if node == (transit.Node{}) {
		return nil
	}
	var children []transit.Node
	for child := range node.NamedChildren() {
		if !webTrivia(child.Kind()) {
			children = append(children, child)
		}
	}
	return children
}
