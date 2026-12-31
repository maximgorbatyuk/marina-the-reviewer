package staticanalysis

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/xo/transit"
)

type javaScenarioProof struct {
	cause, message string
	priority       int
	related        []branchSpan
}

func javaLiteralScenarioProposals(ctx context.Context, group *duplicateGroup, budget *duplicateBudget) []literalProposal {
	var proposals []literalProposal
	index := map[string]int{}
	for i, occurrence := range group.after {
		if ctx.Err() != nil || !budget.take() {
			return nil
		}
		file := occurrence.file
		for _, proof := range file.source.metrics.javaScenarios[occurrence.literal.span.start] {
			cause := "java-scenario:" + file.source.path + ":" + proof.cause
			if j, ok := index[cause]; ok {
				proposals[j].anchors = append(proposals[j].anchors, i)
				continue
			}
			proposal := literalProposal{cause: cause, message: proof.message, priority: proof.priority, anchors: []int{i}}
			for _, span := range proof.related {
				proposal.related = append(proposal.related, RelatedLocation{Path: file.source.path, Range: file.position(span)})
			}
			index[cause] = len(proposals)
			proposals = append(proposals, proposal)
		}
	}
	return proposals
}

type javaScenarioFile struct {
	javaLiteralSyntax
	input  javaLexicalInput
	left   int
	proofs map[int][]javaScenarioProof
}

type javaScenarioClass struct {
	*javaScenarioFile
	methods map[string][]transit.Node
	fields  map[string]transit.Node
	members map[string]transit.Node
}

type javaScenarioMethod struct {
	*javaScenarioClass
	node, body           transit.Node
	calls, constructions []transit.Node
	locals               map[string]transit.Node
	writes               map[string]bool
}

func javaScenarioEvidence(ctx context.Context, input javaLexicalInput, root transit.Node) map[int][]javaScenarioProof {
	f := &javaScenarioFile{
		javaLiteralSyntax: javaLiteralSyntax{ctx, input.data},
		input:             input, left: maxTreeNodes, proofs: map[int][]javaScenarioProof{},
	}
	var scan func(transit.Node)
	scan = func(node transit.Node) {
		for child := range node.NamedChildren() {
			if !f.take() {
				return
			}
			switch child.Kind() {
			case "class_declaration", "record_declaration", "enum_declaration":
				if body := javaScenarioChild(child, "body"); body != (transit.Node{}) {
					f.class(body)
					scan(body)
				}
			}
		}
	}
	scan(root)
	if f.left < 0 || ctx.Err() != nil {
		return nil
	}
	return f.proofs
}

func (f *javaScenarioFile) take() bool {
	f.left--
	return f.left >= 0 && f.ctx.Err() == nil
}

func (f *javaScenarioFile) span(node transit.Node) branchSpan {
	return f.input.originalSpan(javaBranchSpan(node))
}

func (f *javaScenarioFile) record(cause, message string, priority int, anchors, related []transit.Node) {
	proof := javaScenarioProof{cause: cause, message: message, priority: priority}
	for _, node := range related {
		if span := f.span(node); span.valid() {
			proof.related = append(proof.related, span)
		}
	}
	for _, node := range anchors {
		if span := f.span(node); span.valid() {
			f.proofs[span.start] = append(f.proofs[span.start], proof)
		}
	}
}

func (f *javaScenarioFile) class(body transit.Node) {
	class := &javaScenarioClass{javaScenarioFile: f, methods: map[string][]transit.Node{}, fields: map[string]transit.Node{}, members: map[string]transit.Node{}}
	var tests []transit.Node
	for node := range body.NamedChildren() {
		if !f.take() {
			return
		}
		switch node.Kind() {
		case "method_declaration":
			name := f.field(node, "name")
			class.methods[name] = append(class.methods[name], node)
			if f.hasTestAnnotation(node, javaScenarioTestAnnotation) {
				tests = append(tests, node)
			}
		case "field_declaration":
			for member := range node.ChildrenByFieldName("declarator") {
				class.members[class.field(member, "name")] = member
			}
			class.recordField(node)
		}
	}
	var checks []javaScenarioCheck
	for _, node := range tests {
		method, ok := class.method(node)
		if !ok {
			continue
		}
		checks = append(checks, method.fixtureChecks()...)
		method.requestScenarios()
	}
	class.recordFixtureChecks(checks)
}

func javaScenarioTestAnnotation(name string) bool {
	return name == "Test" || name == "ParameterizedTest" || name == "RepeatedTest" || name == "TestTemplate"
}

func (c *javaScenarioClass) recordField(node transit.Node) {
	if c.field(node, "type") != "String" && c.field(node, "type") != "java.lang.String" {
		return
	}
	var static, final bool
	for child := range node.NamedChildren() {
		if child.Kind() != "modifiers" {
			continue
		}
		for modifier := range child.Children() {
			static = static || modifier.Kind() == "static"
			final = final || modifier.Kind() == "final"
		}
	}
	if !static || !final {
		return
	}
	for child := range node.NamedChildren() {
		if child.Kind() == "variable_declarator" {
			value := javaScenarioChild(child, "value")
			if javaLiteralKind(value) == "string_literal" {
				c.fields[c.field(child, "name")] = value
			}
		}
	}
}

func (c *javaScenarioClass) method(node transit.Node) (*javaScenarioMethod, bool) {
	body := javaScenarioChild(node, "body")
	if body == (transit.Node{}) {
		return nil, false
	}
	m := &javaScenarioMethod{
		javaScenarioClass: c, node: node, body: body,
		locals: map[string]transit.Node{}, writes: map[string]bool{},
	}
	complete := c.walk(body, func(node transit.Node) bool {
		switch node.Kind() {
		case "method_invocation":
			m.calls = append(m.calls, node)
		case "object_creation_expression":
			m.constructions = append(m.constructions, node)
		case "variable_declarator":
			parent, _ := node.Parent()
			if javaLiteralKind(parent) != "local_variable_declaration" {
				return true
			}
			name := c.field(node, "name")
			if _, exists := m.locals[name]; exists {
				m.writes[name] = true
			}
			m.locals[name] = node
		case "assignment_expression":
			m.writes[c.field(node, "left")] = true
		case "update_expression":
			for child := range node.NamedChildren() {
				m.writes[c.text(child)] = true
			}
		case "formal_parameter", "inferred_parameters", "catch_formal_parameter", "lambda_expression":
			// A nested parameter can shadow an outer binding.
			for _, parameter := range javaScenarioNestedParameters(node) {
				m.writes[c.text(parameter)] = true
			}
		}
		return true
	})
	return m, complete
}

func javaScenarioNestedParameters(node transit.Node) []transit.Node {
	switch node.Kind() {
	case "formal_parameter", "catch_formal_parameter":
		return []transit.Node{javaScenarioChild(node, "name")}
	case "lambda_expression":
		p := javaScenarioChild(node, "parameters")
		if javaLiteralKind(p) == "identifier" {
			return []transit.Node{p}
		}
	case "inferred_parameters":
		return javaScenarioChildren(node)
	}
	return nil
}

func (f *javaScenarioFile) walk(node transit.Node, visit func(transit.Node) bool) bool {
	var walk func(transit.Node, int) bool
	walk = func(node transit.Node, depth int) bool {
		if !f.take() || depth > maxTreeDepth {
			return false
		}
		if node == (transit.Node{}) || !visit(node) {
			return true
		}
		for child := range node.NamedChildren() {
			if !walk(child, depth+1) {
				return false
			}
		}
		return true
	}
	return walk(node, 0)
}

func javaScenarioChild(node transit.Node, field string) transit.Node {
	if node == (transit.Node{}) {
		return transit.Node{}
	}
	child, _ := node.ChildByFieldName(field)
	return child
}

func javaScenarioChildren(node transit.Node) []transit.Node {
	var children []transit.Node
	if node != (transit.Node{}) {
		for child := range node.NamedChildren() {
			if !javaComment(child.Kind()) {
				children = append(children, child)
			}
		}
	}
	return children
}

func javaScenarioContains(outer, inner transit.Node) bool {
	return outer != (transit.Node{}) && inner != (transit.Node{}) &&
		outer.StartByte() <= inner.StartByte() && outer.EndByte() >= inner.EndByte()
}

func javaScenarioEqual(a, b transit.Node) bool {
	return a != (transit.Node{}) && b != (transit.Node{}) && a.Equal(b)
}

func (f *javaScenarioFile) invocation(node transit.Node) javaLiteralCall {
	if javaLiteralKind(node) != "method_invocation" {
		return javaLiteralCall{}
	}
	return javaLiteralCall{
		node: node, receiver: javaScenarioChild(node, "object"),
		args: javaScenarioChild(node, "arguments"), name: f.field(node, "name"),
	}
}

func (f *javaScenarioFile) stringValue(node transit.Node) (string, bool) {
	if javaLiteralKind(node) != "string_literal" || node.EndByte()-node.StartByte() > 4096 {
		return "", false
	}
	return javaStringLiteral(node.Text(f.input.data))
}

func (m *javaScenarioMethod) findLocal(use transit.Node) transit.Node {
	name := m.text(use)
	local := m.locals[name]
	if javaLiteralKind(use) != "identifier" || m.writes[name] || local == (transit.Node{}) ||
		local.EndByte() > use.StartByte() {
		return transit.Node{}
	}
	// A variable declaration belongs to its enclosing lexical block.
	parent, _ := local.Parent()
	block, _ := parent.Parent()
	if !javaScenarioContains(block, use) {
		return transit.Node{}
	}
	return javaScenarioChild(local, "value")
}

func (m *javaScenarioMethod) immutableField(use transit.Node) transit.Node {
	name := m.text(use)
	if javaLiteralKind(use) != "identifier" || m.writes[name] || m.locals[name] != (transit.Node{}) ||
		slices.ContainsFunc(m.parameters(), func(p transit.Node) bool { return m.field(p, "name") == name }) {
		return transit.Node{}
	}
	return m.fields[name]
}

func (m *javaScenarioMethod) parameters() []transit.Node {
	return javaScenarioChildren(javaScenarioChild(m.node, "parameters"))
}

func (m *javaScenarioMethod) cause(kind string, node transit.Node) string {
	return fmt.Sprintf("%s:%d", kind, m.span(node).start)
}

func (f *javaScenarioFile) chain(node transit.Node) []javaLiteralCall {
	var calls []javaLiteralCall
	for call := f.invocation(node); call.name != "" && f.take(); call = f.invocation(call.receiver) {
		calls = append(calls, call)
	}
	return calls
}

func (f *javaScenarioFile) soleReturn(body transit.Node) transit.Node {
	statements := javaScenarioChildren(body)
	if len(statements) != 1 || statements[0].Kind() != "return_statement" {
		return transit.Node{}
	}
	values := javaScenarioChildren(statements[0])
	if len(values) != 1 {
		return transit.Node{}
	}
	return values[0]
}

func javaScenarioIdentifier(s javaLiteralSyntax, node transit.Node, name string) bool {
	return name != "" && javaLiteralKind(node) == "identifier" && s.text(node) == name
}

func javaScenarioStringType(typ string) bool {
	return typ == "String" || typ == "java.lang.String"
}

func javaScenarioNamedCall(calls []javaLiteralCall, name string) javaLiteralCall {
	for _, call := range calls {
		if call.name == name {
			return call
		}
	}
	return javaLiteralCall{}
}

func javaScenarioSimpleReceiver(s javaLiteralSyntax, node transit.Node) bool {
	return javaLiteralKind(node) == "identifier" || javaLiteralKind(node) == "this" ||
		javaLiteralKind(node) == "field_access" && strings.HasPrefix(s.text(node), "this.")
}
