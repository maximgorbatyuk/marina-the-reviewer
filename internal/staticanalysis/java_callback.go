package staticanalysis

import (
	"context"
	"strconv"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

func javaCallbackSite(ctx context.Context, lambda transit.Node, source []byte) string {
	node := lambda
	for parent, ok := node.Parent(); ok && ctx.Err() == nil; parent, ok = node.Parent() {
		switch parent.Kind() {
		case "cast_expression", "parenthesized_expression":
			node = parent
		case "argument_list":
			call, _ := parent.Parent()
			if javaLiteralKind(call) != "method_invocation" {
				return ""
			}
			role := -1
			args := javaScenarioChildren(parent)
			for i, argument := range args {
				if argument.Equal(node) {
					role = i
					break
				}
			}
			if role >= 0 {
				receiver := ""
				if object := javaScenarioChild(call, "object"); object != (transit.Node{}) {
					receiver = javaSignaturePart(ctx, object, source)
				}
				callee := javaScenarioChild(call, "name").Text(source)
				return review.Hash(receiver + "\x00" + callee + "\x00" + strconv.Itoa(len(args)) + "\x00" + strconv.Itoa(role))
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

func javaForwardingArity(method, body, parameters transit.Node, source []byte) int {
	statements := javaScenarioChildren(body)
	if len(statements) != 1 || (statements[0].Kind() != "return_statement" && statements[0].Kind() != "expression_statement") {
		return 0
	}
	values := javaScenarioChildren(statements[0])
	if len(values) != 1 || values[0].Kind() != "method_invocation" {
		return 0
	}
	call := values[0]
	receiver := javaScenarioChild(call, "object")
	if receiver != (transit.Node{}) && receiver.Kind() != "this" ||
		javaScenarioChild(call, "name").Text(source) != javaScenarioChild(method, "name").Text(source) {
		return 0
	}
	params := javaScenarioChildren(parameters)
	args := javaScenarioChildren(javaScenarioChild(call, "arguments"))
	if len(args) <= len(params) {
		return 0
	}
	for i, param := range params {
		name := javaScenarioChild(param, "name")
		if javaLiteralKind(name) != "identifier" || args[i].Kind() != "identifier" || name.Text(source) != args[i].Text(source) {
			return 0
		}
	}
	return len(args)
}
