package staticanalysis

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

type javaLiteralRole uint8

const (
	javaLiteralOther javaLiteralRole = iota
	javaLiteralRead
	javaLiteralWrite
	javaLiteralResponseKey
	javaLiteralErrorDetail
	javaLiteralReflection
	javaLiteralRunnerProperty
	javaLiteralQueryRead
	javaLiteralQueryParameter
	javaLiteralArgument
	javaLiteralSignatureField
	javaLiteralSignatureInput
)

type javaLiteralEvidence struct {
	role                     javaLiteralRole
	owner, member, slot      string
	receiver, operation      string
	relation, payload, field string
	argument, arguments      int
	region                   string
	test, setup, cleanup     bool
	localReceiver, inFinally bool
	runnerURL                bool
	reader                   javaLiteralReader
	guards                   []javaLiteralOperation
	decoder, signature       string
	binding                  javaLiteralBinding
}

type javaLiteralReader struct {
	operation javaLiteralOperation
	source    string
	parameter int
}

type javaLiteralCall struct {
	node, receiver, args transit.Node
	name                 string
	index                int
}

type javaLiteralSyntax struct {
	ctx   context.Context
	input []byte
}

func collectJavaLiteralEvidence(ctx context.Context, input javaLexicalInput, node transit.Node, owner string) javaLiteralEvidence {
	syntax := javaLiteralSyntax{ctx, input.data}
	evidence := javaLiteralEvidence{owner: owner, argument: -1}
	var calls []javaLiteralCall
	var callable, field, annotation, attribute, assigned transit.Node
	var comparison string
	child := node
	for parent, ok := child.Parent(); ok && ctx.Err() == nil; parent, ok = child.Parent() {
		switch parent.Kind() {
		case "argument_list":
			if call, ok := syntax.call(parent, child); ok {
				calls = append(calls, call)
			}
		case "method_invocation":
			receiver, _ := parent.ChildByFieldName("object")
			if receiver == node && syntax.field(parent, "name") == "equals" {
				args, _ := parent.ChildByFieldName("arguments")
				if args != (transit.Node{}) {
					comparison = syntax.key(javaLiteralCall{args: args}.argument(0))
				}
			}
		case "annotation":
			annotation = parent
		case "element_value_pair":
			attribute = parent
		case "field_declaration", "constant_declaration":
			field = child
		case "variable_declarator":
			assigned, _ = parent.ChildByFieldName("name")
		case "finally_clause", "catch_clause", "if_statement", "switch_rule":
			evidence.inFinally = evidence.inFinally || parent.Kind() == "finally_clause"
			if evidence.region == "" {
				evidence.region = parent.Kind()
			}
		case "method_declaration", "constructor_declaration", "compact_constructor_declaration":
			callable = parent
		}
		if callable != (transit.Node{}) || javaTypeBody(parent.Kind()) {
			break
		}
		child = parent
	}
	evidence.member = syntax.field(callable, "name")
	evidence.test = syntax.testMethod(callable)
	evidence.cleanup = syntax.hasTestAnnotation(callable, func(name string) bool {
		return name == "AfterEach" || name == "AfterAll"
	})
	evidence.setup = syntax.hasTestAnnotation(callable, func(name string) bool {
		return name == "BeforeEach" || name == "BeforeAll"
	})
	if len(calls) != 0 {
		syntax.classifyLiteral(&evidence, node, callable, calls)
	}
	if evidence.role == javaLiteralReflection && evidence.operation == "getField" {
		evidence.payload = syntax.key(assigned)
	}
	if comparison != "" {
		evidence.slot = "comparison:" + comparison
	}
	if annotation != (transit.Node{}) {
		syntax.classifyAnnotation(&evidence, annotation, attribute, callable)
	}
	if field != (transit.Node{}) && evidence.role == javaLiteralOther && evidence.slot == "" {
		evidence.slot = "field:" + syntax.field(field, "name")
	}
	if signature, ok := parseJavaConfigKey(syntax.text(node)); ok {
		switch {
		case field != (transit.Node{}):
			evidence.role = javaLiteralSignatureField
			evidence.field = syntax.field(field, "name")
		case evidence.test:
			switch {
			case shortJavaName(syntax.field(annotation, "name")) == "ValueSource":
				params := javaScenarioChildren(javaScenarioChild(callable, "parameters"))
				if len(params) == 1 && javaScenarioStringType(syntax.field(params[0], "type")) {
					evidence.decoder = syntax.configDecoder(callable, syntax.field(params[0], "name"), owner)
				}
			case len(calls) != 0 && calls[0].name == "decode" && calls[0].index == 0:
				evidence.decoder = syntax.decodeReceiver(callable, calls[0].receiver, owner)
			case assigned != (transit.Node{}):
				evidence.decoder = syntax.configDecoder(callable, syntax.text(assigned), owner)
			}
			if evidence.decoder != "" {
				evidence.role = javaLiteralSignatureInput
			}
		}
		evidence.relation = signature
	}
	return evidence
}

func (s javaLiteralSyntax) field(node transit.Node, field string) string {
	if node == (transit.Node{}) {
		return ""
	}
	child, _ := node.ChildByFieldName(field)
	return s.text(child)
}

func (s javaLiteralSyntax) text(node transit.Node) string {
	const maxEvidenceBytes = 512
	if node == (transit.Node{}) || node.EndByte()-node.StartByte() > maxEvidenceBytes {
		return ""
	}
	return node.Text(s.input)
}

func (s javaLiteralSyntax) key(node transit.Node) string {
	if s.text(node) == "" {
		return ""
	}
	return review.Hash(javaSignaturePart(s.ctx, node, s.input))
}

func (s javaLiteralSyntax) call(args, child transit.Node) (javaLiteralCall, bool) {
	node, ok := args.Parent()
	if !ok {
		return javaLiteralCall{}, false
	}
	receiver, _ := node.ChildByFieldName("object")
	call := javaLiteralCall{node: node, receiver: receiver, args: args, index: javaLiteralArgIndex(args, child)}
	switch node.Kind() {
	case "method_invocation":
		call.name = s.field(node, "name")
	case "object_creation_expression":
		call.name = "new:" + s.field(node, "type")
	case "explicit_constructor_invocation":
		call.name = s.field(node, "constructor")
		if call.name == "" {
			if first, ok := node.Child(0); ok {
				call.name = first.Kind()
			}
		}
	}
	return call, call.name != "" && call.index >= 0
}

func javaLiteralArgIndex(args, child transit.Node) int {
	index := 0
	for arg := range args.NamedChildren() {
		if javaComment(arg.Kind()) {
			continue
		}
		if arg == child {
			return index
		}
		index++
	}
	return -1
}

func (call javaLiteralCall) argument(index int) transit.Node {
	if call.args == (transit.Node{}) {
		return transit.Node{}
	}
	for arg := range call.args.NamedChildren() {
		if javaComment(arg.Kind()) {
			continue
		}
		if index == 0 {
			return arg
		}
		index--
	}
	return transit.Node{}
}

func (s javaLiteralSyntax) classifyLiteral(e *javaLiteralEvidence, literal, callable transit.Node, calls []javaLiteralCall) {
	call := calls[0]
	receiver := s.text(call.receiver)
	e.role, e.operation = javaLiteralArgument, call.name
	e.receiver, e.argument, e.arguments = s.key(call.receiver), call.index, call.args.NamedChildCount()
	e.slot = fmt.Sprintf("call:%s/%s/%d", call.name, e.receiver, call.index)
	switch {
	case receiver == "ReflectionTestUtils" && call.index == 1 && (call.name == "getField" || call.name == "setField"):
		target := call.argument(0)
		e.role, e.receiver = javaLiteralReflection, s.key(target)
		switch javaLiteralKind(target) {
		case "identifier":
			e.field = s.text(target)
			e.localReceiver = s.localBinding(callable, target)
		case "field_access":
			if s.field(target, "object") == "this" {
				e.field = s.field(target, "field")
				e.receiver = review.Hash(e.field)
			}
		}
		e.slot = fmt.Sprintf("reflection:%s/%s", call.name, e.receiver)
		e.payload = s.key(call.argument(2))
	case call.name == "withPropertyValues" && call.index == 0 && call.argument(0).StartByte() == literal.StartByte():
		if root := s.runnerSetup(call.node); root != "" {
			e.role, e.relation = javaLiteralRunnerProperty, root
			e.payload = s.key(call.argument(0))
			e.runnerURL = s.runnerConnection(call.argument(0))
		}
	case call.name == "getOrDefault" && call.index == 0 && s.field(call.receiver, "name") == "queries":
		e.role, e.relation = javaLiteralQueryRead, s.referencedConfigKey(callable)
	case call.name == "path" && call.index == 0:
		e.role = javaLiteralRead
		root := s.pathRoot(call.receiver)
		e.receiver = s.key(root)
		e.relation, e.reader = s.readerOrigin(callable, root, e.owner)
		e.field = s.literalPathPrefix(call.receiver, root)
	case call.name == "get" && call.index == 0:
		e.role = javaLiteralRead
		e.binding, _ = s.sourceBinding(callable, call.receiver)
		e.reader = s.literalReader(callable, e.owner, e.binding)
	case call.name == "put" && call.index == 0:
		e.role, e.payload = javaLiteralWrite, s.key(call.argument(1))
		e.binding, _ = s.sourceBinding(callable, call.receiver)
	case receiver == "Map" && call.name == "of":
		s.classifyMap(e, callable, call, calls[1:])
	case call.name == "equals" && call.index == 0:
		e.slot = "comparison:" + e.receiver
	}
}

func (s javaLiteralSyntax) localBinding(callable, target transit.Node) bool {
	if callable == (transit.Node{}) {
		return false
	}
	name := s.text(target)
	return !s.visit(callable, target.StartByte(), func(node transit.Node) bool {
		switch node.Kind() {
		case "variable_declarator", "formal_parameter", "catch_formal_parameter":
			return s.field(node, "name") != name
		}
		return true
	})
}

func (s javaLiteralSyntax) classifyMap(e *javaLiteralEvidence, callable transit.Node, call javaLiteralCall, outer []javaLiteralCall) {
	if call.index%2 == 0 {
		e.role = javaLiteralWrite
	}
	if len(outer) == 0 {
		return
	}
	construction := outer[0]
	if !s.errorConstruction(callable, construction) {
		return
	}
	symbolic := s.structuredErrorArguments(construction)
	if symbolic < 2 && (construction.name != "super" || symbolic < 1) {
		return
	}
	e.role = javaLiteralResponseKey
	if call.index%2 == 1 {
		if symbolic < 2 {
			e.role = javaLiteralArgument
			return
		}
		e.role = javaLiteralErrorDetail
		e.field = s.key(call.argument(call.index - 1))
	}
	e.relation = construction.name
	e.payload = s.errorShape(construction)
	e.guards = s.controllingCalls(construction.node, callable, e.owner)
}

func javaExceptionType(name string) bool {
	return name == "Throwable" || strings.HasSuffix(name, "Exception") || strings.HasSuffix(name, "Error")
}

func (s javaLiteralSyntax) errorConstruction(callable transit.Node, call javaLiteralCall) bool {
	if callable == (transit.Node{}) {
		return false
	}
	if call.name == "super" {
		body, bodyOK := callable.Parent()
		if !bodyOK {
			return false
		}
		owner, _ := body.Parent()
		parentType := javaScenarioChild(owner, "superclass")
		return slices.ContainsFunc(javaScenarioChildren(parentType), func(node transit.Node) bool {
			return javaExceptionType(s.text(node))
		})
	}
	if !strings.HasPrefix(call.name, "new:") {
		return false
	}
	parent, _ := call.node.Parent()
	switch javaLiteralKind(parent) {
	case "throw_statement":
		return true
	case "return_statement":
		return javaExceptionType(s.field(callable, "type"))
	case "variable_declarator":
		name := s.field(parent, "name")
		thrown := false
		s.visit(callable, callable.EndByte(), func(node transit.Node) bool {
			if node.Kind() == "throw_statement" && node.StartByte() > parent.EndByte() {
				terms := javaScenarioChildren(node)
				thrown = len(terms) == 1 && javaScenarioIdentifier(s, terms[0], name)
			}
			return !thrown
		})
		return thrown && javaExceptionType(strings.TrimPrefix(call.name, "new:"))
	}
	return false
}

func (s javaLiteralSyntax) structuredErrorArguments(call javaLiteralCall) int {
	var symbolic int
	for arg := range call.args.NamedChildren() {
		if arg.Kind() == "field_access" || arg.Kind() == "method_invocation" && s.field(arg, "name") == "status" {
			symbolic++
		}
	}
	return symbolic
}

func (s javaLiteralSyntax) errorShape(call javaLiteralCall) string {
	var key strings.Builder
	key.WriteString(call.name)
	for arg := range call.args.NamedChildren() {
		if arg.Kind() != "string_literal" && !javaComment(arg.Kind()) {
			fmt.Fprintf(&key, "/%s", s.key(arg))
		}
	}
	return review.Hash(key.String())
}

func (s javaLiteralSyntax) classifyAnnotation(e *javaLiteralEvidence, annotation, attribute, callable transit.Node) {
	name, slot := s.field(annotation, "name"), s.field(attribute, "key")
	if slot == "" {
		slot = "value"
	}
	e.slot = "annotation:" + name + "/" + slot
	if shortJavaName(name) == "RequestParam" && (slot == "name" || slot == "value") {
		e.role = javaLiteralQueryParameter
		e.relation = s.field(callable, "name")
		e.signature = s.configSignature(callable)
	}
}

func shortJavaName(name string) string {
	if i := strings.LastIndexByte(name, '.'); i >= 0 {
		return name[i+1:]
	}
	return name
}

func (s javaLiteralSyntax) testMethod(callable transit.Node) bool {
	return s.hasTestAnnotation(callable, func(name string) bool {
		switch name {
		case "Test", "ParameterizedTest", "RepeatedTest", "TestFactory", "TestTemplate", "BeforeEach", "BeforeAll", "AfterEach", "AfterAll":
			return true
		}
		return false
	})
}

func (s javaLiteralSyntax) hasTestAnnotation(callable transit.Node, accept func(string) bool) bool {
	if callable == (transit.Node{}) {
		return false
	}
	for modifiers := range callable.NamedChildren() {
		if modifiers.Kind() != "modifiers" {
			continue
		}
		for annotation := range modifiers.NamedChildren() {
			if accept(shortJavaName(s.field(annotation, "name"))) {
				return true
			}
		}
	}
	return false
}

func (s javaLiteralSyntax) pathRoot(node transit.Node) transit.Node {
	for javaLiteralKind(node) == "method_invocation" && s.field(node, "name") == "path" {
		node, _ = node.ChildByFieldName("object")
	}
	return node
}

func (s javaLiteralSyntax) literalPathPrefix(node, root transit.Node) string {
	var keys []string
	for !javaScenarioEqual(node, root) && javaLiteralKind(node) == "method_invocation" && s.ctx.Err() == nil {
		call, ok := s.callNode(node)
		if !ok || call.name != "path" {
			return ""
		}
		keys = append(keys, s.key(call.argument(0)))
		node = call.receiver
	}
	return strings.Join(keys, "/")
}

func (s javaLiteralSyntax) readerOrigin(callable, root transit.Node, owner string) (string, javaLiteralReader) {
	value := root
	if javaLiteralKind(root) == "identifier" {
		binding, declaration := s.sourceBinding(callable, root)
		if binding.assignment != 0 || javaLiteralKind(declaration) != "variable_declarator" {
			return "", javaLiteralReader{}
		}
		value = javaScenarioChild(declaration, "value")
	}
	if javaLiteralKind(value) != "method_invocation" || s.field(value, "name") != "readTree" {
		return "", javaLiteralReader{}
	}
	call, ok := s.callNode(value)
	if !ok || len(javaScenarioChildren(call.args)) != 1 {
		return "", javaLiteralReader{}
	}
	binding, _ := s.sourceBinding(callable, call.argument(0))
	return s.key(call.receiver), s.literalReader(callable, owner, binding)
}

func (s javaLiteralSyntax) callNode(node transit.Node) (javaLiteralCall, bool) {
	if node == (transit.Node{}) {
		return javaLiteralCall{}, false
	}
	args, ok := node.ChildByFieldName("arguments")
	if !ok {
		return javaLiteralCall{}, false
	}
	receiver, _ := node.ChildByFieldName("object")
	return javaLiteralCall{node: node, receiver: receiver, args: args, name: s.field(node, "name")}, true
}

func (s javaLiteralSyntax) literalReader(callable transit.Node, owner string, binding javaLiteralBinding) javaLiteralReader {
	if callable == (transit.Node{}) {
		return javaLiteralReader{}
	}
	params := javaScenarioChildren(javaScenarioChild(callable, "parameters"))
	op := javaLiteralOperation{owner, s.field(callable, "name"), len(params)}
	if binding.assignment == 0 {
		if i := slices.IndexFunc(params, func(param transit.Node) bool { return param.StartByte()+1 == binding.declaration }); i >= 0 {
			return javaLiteralReader{operation: op, parameter: i}
		}
		if binding.declaration == 0 {
			return javaLiteralReader{operation: op, source: binding.name, parameter: -1}
		}
	}
	return javaLiteralReader{operation: op, parameter: -1}
}

func (s javaLiteralSyntax) controllingCalls(node, callable transit.Node, owner string) []javaLiteralOperation {
	var guards []javaLiteralOperation
	child := node
	for parent, ok := child.Parent(); ok && parent != callable; parent, ok = child.Parent() {
		if parent.Kind() == "if_statement" &&
			javaScenarioEqual(child, javaScenarioChild(parent, "consequence")) {
			guards = s.positiveConditions(guards, javaScenarioChild(parent, "condition"), owner, 0)
		}
		child = parent
	}
	return guards
}

func (s javaLiteralSyntax) positiveConditions(guards []javaLiteralOperation, condition transit.Node, owner string, depth int) []javaLiteralOperation {
	if depth == 16 || s.ctx.Err() != nil {
		return guards
	}
	condition = javaUnwrapValue(condition)
	switch javaLiteralKind(condition) {
	case "method_invocation":
		if call, ok := s.callNode(condition); ok && (call.receiver == (transit.Node{}) || call.receiver.Kind() == "this") {
			return append(guards, javaLiteralOperation{owner, call.name, len(javaScenarioChildren(call.args))})
		}
	case "binary_expression":
		if s.field(condition, "operator") == "&&" {
			guards = s.positiveConditions(guards, javaScenarioChild(condition, "left"), owner, depth+1)
			return s.positiveConditions(guards, javaScenarioChild(condition, "right"), owner, depth+1)
		}
	}
	return guards
}

func (s javaLiteralSyntax) runnerSetup(node transit.Node) string {
	var config []string
	var valid bool
	for javaLiteralKind(node) == "method_invocation" && s.ctx.Err() == nil {
		name := s.field(node, "name")
		switch name {
		case "withConfiguration", "withUserConfiguration", "withBean":
			args, _ := node.ChildByFieldName("arguments")
			if key := s.key(args); key != "" {
				config = append(config, name+key)
			}
		}
		node, _ = node.ChildByFieldName("object")
	}
	if javaLiteralKind(node) == "object_creation_expression" {
		valid = strings.HasSuffix(s.field(node, "type"), "ContextRunner")
	}
	if !valid || len(config) == 0 {
		return ""
	}
	return review.Hash(strings.Join(config, "/"))
}

func (s javaLiteralSyntax) runnerConnection(argument transit.Node) bool {
	var property, port, route bool
	s.visit(argument, argument.EndByte(), func(node transit.Node) bool {
		switch node.Kind() {
		case "string_literal":
			value, ok := javaStringLiteral(s.text(node))
			if ok {
				_, url, assigned := strings.Cut(value, "=")
				property = property || assigned && (strings.HasPrefix(url, "http://") || strings.HasPrefix(url, "https://"))
				route = route || strings.HasPrefix(value, "/")
			}
		case "method_invocation":
			name := s.field(node, "name")
			port = port || name == "port" || name == "getPort"
		}
		return !property || !port || !route
	})
	return property && port && route
}

func (s javaLiteralSyntax) referencedConfigKey(callable transit.Node) string {
	if callable == (transit.Node{}) {
		return ""
	}
	body, ok := callable.ChildByFieldName("body")
	if !ok {
		return ""
	}
	var key string
	for statement := range body.NamedChildren() {
		if statement.Kind() != "if_statement" {
			break
		}
		condition, _ := statement.ChildByFieldName("condition")
		if condition == (transit.Node{}) {
			continue
		}
		s.visit(condition, condition.EndByte(), func(node transit.Node) bool {
			if node.Kind() == "method_invocation" && s.field(node, "name") == "equals" {
				receiver, _ := node.ChildByFieldName("object")
				if javaLiteralKind(receiver) == "identifier" {
					key = s.text(receiver)
				}
			}
			return key == ""
		})
	}
	return key
}

func (s javaLiteralSyntax) configDecoder(callable transit.Node, name, owner string) string {
	if name == "" || callable == (transit.Node{}) {
		return ""
	}
	declarations := 0
	var target string
	complete := s.visit(callable, callable.EndByte(), func(node transit.Node) bool {
		switch node.Kind() {
		case "variable_declarator", "formal_parameter":
			if s.field(node, "name") == name {
				declarations++
			}
		case "assignment_expression":
			if s.field(node, "left") == name {
				return false
			}
		case "method_invocation":
			if s.field(node, "name") == "decode" {
				call, ok := s.callNode(node)
				if ok && declarations == 1 && javaScenarioIdentifier(s, call.argument(0), name) {
					resolved := s.decodeReceiver(callable, call.receiver, owner)
					if resolved == "" || target != "" && target != resolved {
						return false
					}
					target = resolved
				}
			}
		}
		return true
	})
	if complete && declarations == 1 {
		return target
	}
	return ""
}

func (s javaLiteralSyntax) visit(node transit.Node, before int, visit func(transit.Node) bool) bool {
	const maxEvidenceNodes = 512
	remaining := maxEvidenceNodes
	var walk func(transit.Node) bool
	walk = func(n transit.Node) bool {
		remaining--
		if remaining < 0 || s.ctx.Err() != nil {
			return false
		}
		if n == (transit.Node{}) || n.StartByte() >= before {
			return true
		}
		if !visit(n) {
			return false
		}
		for child := range n.NamedChildren() {
			if !walk(child) {
				return false
			}
		}
		return true
	}
	return walk(node)
}

func javaLiteralKind(node transit.Node) string {
	if node == (transit.Node{}) {
		return ""
	}
	return node.Kind()
}
