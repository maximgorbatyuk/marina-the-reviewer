package staticanalysis

import (
	"fmt"
	"slices"

	"github.com/xo/transit"
)

type javaLiteralInput struct {
	caller, parameter int
	source            javaLiteralBinding
}

type javaLiteralLocalCall struct {
	owner string
	call  javaLiteralCall
}

type javaLiteralBinding struct {
	name        string
	declaration int
	assignment  int
}

func (s javaLiteralSyntax) sourceBinding(callable, source transit.Node) (javaLiteralBinding, transit.Node) {
	if callable == (transit.Node{}) {
		return javaLiteralBinding{}, transit.Node{}
	}
	name := s.text(source)
	explicitField := javaLiteralKind(source) == "field_access" && s.field(source, "object") == "this"
	if explicitField {
		name = s.field(source, "field")
	} else if javaLiteralKind(source) != "identifier" {
		return javaLiteralBinding{}, transit.Node{}
	}
	binding := javaLiteralBinding{name: name}
	var declaration transit.Node
	complete := s.visit(callable, source.StartByte(), func(node transit.Node) bool {
		switch node.Kind() {
		case "formal_parameter", "catch_formal_parameter":
			if !explicitField && s.field(node, "name") == name {
				params, _ := node.Parent()
				owner, _ := params.Parent()
				if javaScenarioContains(owner, source) {
					declaration = node
				}
			}
		case "variable_declarator":
			if !explicitField && s.field(node, "name") == name {
				statement, _ := node.Parent()
				scope, _ := statement.Parent()
				if javaScenarioContains(scope, source) && node.EndByte() <= source.StartByte() {
					declaration = node
					binding.assignment = 0
				}
			}
		case "assignment_expression":
			if node.EndByte() <= source.StartByte() {
				left := s.field(node, "left")
				if left == name || left == "this."+name {
					binding.assignment = node.StartByte() + 1
				}
			}
		}
		return true
	})
	if !complete || name == "" {
		return javaLiteralBinding{}, transit.Node{}
	}
	if declaration != (transit.Node{}) {
		binding.declaration = declaration.StartByte() + 1
	}
	return binding, declaration
}

func (catalog *javaLiteralCatalog) recordReaderInputs(s javaLiteralSyntax, literals []duplicateLiteral, calls []javaLiteralLocalCall) {
	slots := make(map[javaLiteralOperation]map[int]bool)
	for _, literal := range literals {
		reader := literal.java.reader
		if literal.java.role != javaLiteralRead || reader.operation.name == "" || reader.parameter < 0 {
			continue
		}
		if slots[reader.operation] == nil {
			slots[reader.operation] = make(map[int]bool)
		}
		slots[reader.operation][reader.parameter] = true
	}
	if len(slots) < 2 {
		return
	}
	for _, local := range calls {
		if s.ctx.Err() != nil {
			return
		}
		call := local.call
		args := javaScenarioChildren(call.args)
		op := javaLiteralOperation{local.owner, call.name, len(args)}
		if wanted := slots[op]; wanted != nil {
			catalog.recordInputCall(s, op, call, args, wanted)
		}
	}
}

func (catalog *javaLiteralCatalog) recordInputCall(s javaLiteralSyntax, op javaLiteralOperation, call javaLiteralCall, args []transit.Node, wanted map[int]bool) {
	caller := javaLiteralEnclosingMethod(call.node)
	if caller == (transit.Node{}) {
		return
	}
	for i, arg := range args {
		if !wanted[i] {
			continue
		}
		binding, _ := s.sourceBinding(caller, arg)
		if binding.declaration == 0 {
			continue
		}
		if catalog.inputs == nil {
			catalog.inputs = make(map[javaLiteralOperation]map[javaLiteralInput]bool)
		}
		if catalog.inputs[op] == nil {
			catalog.inputs[op] = make(map[javaLiteralInput]bool)
		}
		catalog.inputs[op][javaLiteralInput{caller.StartByte(), i, binding}] = true
	}
}

func javaLiteralEnclosingMethod(node transit.Node) transit.Node {
	for parent, ok := node.Parent(); ok; parent, ok = parent.Parent() {
		switch parent.Kind() {
		case "method_declaration", "constructor_declaration", "compact_constructor_declaration":
			return parent
		case "lambda_expression", "class_body":
			return transit.Node{}
		}
	}
	return transit.Node{}
}

func (catalog javaLiteralCatalog) sharedReader(a, b javaLiteralReader) string {
	if a.source != "" && a.source == b.source && catalog.fields[javaLiteralReference{a.operation.owner, a.source}] {
		return "field/" + a.source
	}
	if a.operation.name == "" || b.operation.name == "" || a.parameter < 0 || b.parameter < 0 ||
		catalog.operations[a.operation] != 1 || catalog.operations[b.operation] != 1 {
		return ""
	}
	var source javaLiteralInput
	found := false
	for key := range catalog.inputs[a.operation] {
		if key.parameter == a.parameter {
			key.parameter = b.parameter
			if catalog.inputs[b.operation][key] {
				if found && key.source != source.source {
					return ""
				}
				source, found = key, true
			}
		}
	}
	if !found {
		return ""
	}
	return fmt.Sprintf("binding/%d/%d/%d", source.caller, source.source.declaration, source.source.assignment)
}

func (catalog javaLiteralCatalog) guardedCreation(owner, typeName string, operation javaLiteralOperation) bool {
	return catalog.operations[operation] == 1 &&
		slices.Contains(catalog.created[javaLiteralReference{owner, typeName}], operation)
}
