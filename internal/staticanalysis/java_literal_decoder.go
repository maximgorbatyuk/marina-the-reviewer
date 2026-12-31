package staticanalysis

import "github.com/xo/transit"

func (s javaLiteralSyntax) decodeReceiver(callable, receiver transit.Node, owner string) string {
	switch javaLiteralKind(receiver) {
	case "", "this":
		return owner
	case "object_creation_expression":
		return s.field(receiver, "type")
	case "identifier", "field_access":
		return s.decoderVariableType(callable, receiver)
	}
	return ""
}

func (s javaLiteralSyntax) decoderVariableType(callable, receiver transit.Node) string {
	if callable == (transit.Node{}) {
		return ""
	}
	name := s.text(receiver)
	if receiver.Kind() == "field_access" {
		if s.field(receiver, "object") != "this" {
			return ""
		}
		name = s.field(receiver, "field")
	} else {
		for _, param := range javaScenarioChildren(javaScenarioChild(callable, "parameters")) {
			if s.field(param, "name") == name {
				return s.field(param, "type")
			}
		}
		var localType string
		if !s.visit(callable, receiver.StartByte(), func(node transit.Node) bool {
			if node.Kind() == "variable_declarator" && s.field(node, "name") == name {
				decl, _ := node.Parent()
				block, _ := decl.Parent()
				if javaScenarioContains(block, receiver) {
					localType = s.variableType(node, decl)
				}
			}
			return true
		}) {
			return ""
		}
		if localType != "" {
			return localType
		}
	}
	body, ok := callable.Parent()
	if !ok || !javaTypeBody(body.Kind()) {
		return ""
	}
	for field := range body.NamedChildren() {
		if field.Kind() != "field_declaration" {
			continue
		}
		for member := range field.ChildrenByFieldName("declarator") {
			if s.field(member, "name") == name {
				return s.variableType(member, field)
			}
		}
	}
	return ""
}

func (s javaLiteralSyntax) variableType(declarator, declaration transit.Node) string {
	typ := s.field(declaration, "type")
	if value := javaScenarioChild(declarator, "value"); typ == "var" && value != (transit.Node{}) {
		if value.Kind() == "object_creation_expression" {
			return s.field(value, "type")
		}
		return ""
	}
	return typ
}
