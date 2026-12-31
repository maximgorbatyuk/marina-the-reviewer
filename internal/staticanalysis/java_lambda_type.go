package staticanalysis

import (
	"context"
	"maps"

	"github.com/xo/transit"
)

type javaFunctionalSignature struct {
	parameters, booleans int
}

func javaFunctionalInterface(ctx context.Context, node transit.Node, source []byte) *javaFunctionalSignature {
	body := javaScenarioChild(node, "body")
	var signature *javaFunctionalSignature
	if javaHasChildKind(node, "extends_interfaces") {
		return nil
	}
	for member := range body.NamedChildren() {
		if ctx.Err() != nil {
			return nil
		}
		if member.Kind() != "method_declaration" || javaScenarioChild(member, "body") != (transit.Node{}) {
			continue
		}
		if signature != nil || javaScenarioChild(member, "type_parameters") != (transit.Node{}) {
			return nil
		}
		args := javaScenarioChild(member, "parameters")
		parameters, _ := javaParameterSignature(ctx, args, source)
		booleans, unknown := javaBooleanParameters(args, source)
		if unknown != 0 {
			return nil
		}
		signature = &javaFunctionalSignature{parameters, booleans}
	}
	return signature
}

func javaLambdaTarget(ctx context.Context, lambda transit.Node, source []byte) string {
	for node := lambda; ctx.Err() == nil; {
		parent, ok := node.Parent()
		if !ok {
			return ""
		}
		switch parent.Kind() {
		case "parenthesized_expression", "ternary_expression":
			node = parent
		case "cast_expression":
			return javaNominalType(javaScenarioChild(parent, "type"), source)
		case "variable_declarator":
			declaration, _ := parent.Parent()
			if javaScenarioChild(parent, "dimensions") == (transit.Node{}) {
				return javaNominalType(javaScenarioChild(declaration, "type"), source)
			}
			return ""
		case "argument_list":
			return javaLambdaArgumentTarget(ctx, node, parent, source)
		default:
			return ""
		}
	}
	return ""
}

func javaLambdaArgumentTarget(ctx context.Context, node, args transit.Node, source []byte) string {
	call, _ := args.Parent()
	if javaLiteralKind(call) != "method_invocation" {
		return ""
	}
	receiver := javaScenarioChild(call, "object")
	if receiver != (transit.Node{}) && receiver.Kind() != "this" {
		return ""
	}
	name := javaScenarioChild(call, "name").Text(source)
	switch name {
	case "equals", "hashCode", "toString", "getClass", "clone", "finalize", "wait", "notify", "notifyAll":
		return ""
	}
	arity, position := 0, -1
	for value := range args.NamedChildren() {
		if !javaComment(value.Kind()) {
			if value.Equal(node) {
				position = arity
			}
			arity++
		}
	}
	if position < 0 {
		return ""
	}
	for body, ok := call.Parent(); ok && ctx.Err() == nil; body, ok = body.Parent() {
		if !javaTypeBody(body.Kind()) {
			continue
		}
		owner, _ := body.Parent()
		if javaLiteralKind(owner) != "class_declaration" || javaScenarioChild(owner, "superclass") != (transit.Node{}) ||
			javaScenarioChild(owner, "interfaces") != (transit.Node{}) {
			return ""
		}
		return javaUniqueMethodTarget(ctx, body, source, name, position, arity)
	}
	return ""
}

func javaUniqueMethodTarget(ctx context.Context, body transit.Node, source []byte, name string, position, arity int) string {
	target := ""
	matches := 0
	for member := range body.NamedChildren() {
		if ctx.Err() != nil {
			return ""
		}
		if member.Kind() != "method_declaration" || javaScenarioChild(member, "name").Text(source) != name {
			continue
		}
		parameters := javaScenarioChild(member, "parameters")
		count, _ := javaParameterSignature(ctx, parameters, source)
		if javaHasChildKind(parameters, "spread_parameter") {
			if arity >= count-1 {
				return ""
			}
			continue
		}
		if arity == count {
			matches++
			if matches > 1 || javaScenarioChild(member, "type_parameters") != (transit.Node{}) {
				return ""
			}
			i := 0
			for parameter := range parameters.NamedChildren() {
				if parameter.Kind() != "formal_parameter" {
					continue
				}
				if i == position && javaScenarioChild(parameter, "dimensions") == (transit.Node{}) {
					target = javaNominalType(javaScenarioChild(parameter, "type"), source)
				}
				i++
			}
		}
	}
	return target
}

func javaHasChildKind(node transit.Node, kind string) bool {
	if node != (transit.Node{}) {
		for child := range node.NamedChildren() {
			if child.Kind() == kind {
				return true
			}
		}
	}
	return false
}

func (index typeSourceIndex) resolveJavaLambdaTypes(ctx context.Context, files []analyzedSource) {
	for i := range files {
		file := &files[i]
		for j := range file.metrics.functions {
			if ctx.Err() != nil {
				return
			}
			function := &file.metrics.functions[j]
			if function.javaLambdaTarget == "" || function.booleanUnknown != function.values[MaxParameters] {
				continue
			}
			owner := javaQualifiedName(file.metrics.packageName, function.owner)
			id, ok := index.resolveJava(*file, owner, function.javaLambdaTarget)
			if !ok {
				continue
			}
			signature := index.javaFunctionalSignature(id)
			if signature == nil || signature.parameters != function.values[MaxParameters] {
				continue
			}
			function.values = maps.Clone(function.values)
			function.values[MaxBooleanParameters] = signature.booleans
			function.booleanUnknown = 0
		}
	}
}

func (index typeSourceIndex) javaFunctionalSignature(id typeIdentity) *javaFunctionalSignature {
	if group := index.types[id]; group != nil {
		if len(group.parts) == 1 {
			return group.parts[0].javaSAM
		}
		return nil
	}
	switch id.name {
	case "java.util.function.Predicate", "java.util.function.Function", "java.util.function.Consumer",
		"java.util.function.UnaryOperator":
		return &javaFunctionalSignature{parameters: 1}
	case "java.util.function.BiPredicate", "java.util.function.BiFunction", "java.util.function.BiConsumer",
		"java.util.function.BinaryOperator":
		return &javaFunctionalSignature{parameters: 2}
	}
	return nil
}
