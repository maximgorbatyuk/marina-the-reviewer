package staticanalysis

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/xo/transit"
)

type webVisit struct {
	context       string
	write         bool
	dead          bool
	catch         bool
	typeReference bool
	typeQuery     bool
}

func (m *webSemanticCollector) visit(node, parent transit.Node, scope *webValueScope, visit webVisit) {
	if !m.consume() || webTrivia(node.Kind()) {
		return
	}
	if boundary := m.boundaries[node]; boundary != nil {
		scope = boundary
	}
	if webFunction(node.Kind()) {
		visit.catch = false
		visit.context = ""
	}
	kind := node.Kind()
	if m.duplicates != nil {
		m.noteDuplicateLoader(node, scope)
	}
	switch kind {
	case "import_statement":
		return
	case "export_statement":
		if _, external := node.ChildByFieldName("source"); external {
			return
		}
	case "export_specifier":
		if name, ok := node.ChildByFieldName("name"); ok {
			m.use(scope.resolve(m.identifier(name), false))
			m.use(scope.resolve(m.identifier(name), true))
		}
		return
	case "assignment_expression":
		m.selfAssignment(node, scope, visit.context)
	case "call_expression":
		m.recordTestCallback(node, scope)
	case "jsx_opening_element", "jsx_self_closing_element", "jsx_fragment":
		m.noteJSXStyleName(node, scope)
		for _, factory := range m.jsxFactories {
			if !m.consume() {
				break
			}
			m.use(scope.resolve(factory, false))
		}
	case "binary_expression":
		m.booleanComparison(node, scope)
	case "if_statement":
		if !visit.dead {
			m.unnecessaryElse(node, parent, scope, visit.catch)
		}
	}
	if !visit.write && !m.declarations[node] && webReference(node, parent, m.source) {
		name := m.identifier(node)
		binding := scope.resolve(name, kind == "type_identifier" || visit.typeReference)
		if binding == nil && visit.typeQuery {
			binding = scope.resolve(name, true)
		}
		m.use(binding)
	}
	statements := scope.callable != webFileEvidence && !visit.dead &&
		(kind == "statement_block" || kind == "switch_case" || kind == "switch_default")
	path := webNormal
	for i := 0; i < node.NamedChildCount(); i++ {
		if m.ctx.Err() != nil || m.remaining == 0 {
			break
		}
		child, _ := node.NamedChild(i)
		field := node.FieldNameForNamedChild(i)
		next := visit
		next.context = m.childContext(node, field, visit.context)
		next.write = webSemanticWrite(kind, field, visit.write)
		next.typeReference = kind == "nested_type_identifier" || visit.typeReference && kind == "nested_identifier"
		next.typeQuery = kind == "type_query" || visit.typeQuery && (kind == "member_expression" || kind == "nested_identifier")
		if kind == "try_statement" && field == "body" && !next.catch {
			_, next.catch = node.ChildByFieldName("handler")
		}
		if statements && (kind == "statement_block" || field == "body") {
			if path&webNormal == 0 {
				next.dead = true
				if webExecutableStatement(child) && !webEmptyBranch(m.ctx, child) {
					m.at(scope.callable).record(UnreachableCode, webBranchSpan(child), m.semanticKey(child), "A preceding statement leaves this block on every path")
				}
			} else {
				path = path&^webNormal | m.completion(child)
			}
		}
		m.visit(child, node, scope, next)
	}
}

func (m *webSemanticCollector) noteJSXStyleName(node transit.Node, scope *webValueScope) {
	name, ok := node.ChildByFieldName("name")
	if !ok || name.Kind() != "identifier" || !webReference(name, node, m.source) {
		return
	}
	binding := scope.resolve(m.identifier(name), false)
	if binding == nil || binding.ambiguous || binding.scope.dynamic {
		return
	}
	if m.jsxNames == nil {
		m.jsxNames = make(map[int]bool)
	}
	m.jsxNames[binding.declaration.StartByte()] = true
}

func (m *webSemanticCollector) use(binding *webBinding) {
	if binding != nil {
		binding.used = true
	}
}

func webReference(node, parent transit.Node, source []byte) bool {
	switch node.Kind() {
	case "identifier", "type_identifier", "shorthand_property_identifier", "shorthand_property_identifier_pattern", "undefined":
	default:
		return false
	}
	switch parent.Kind() {
	case "nested_type_identifier":
		name, ok := parent.ChildByFieldName("name")
		return !ok || !name.Equal(node)
	case "jsx_opening_element", "jsx_closing_element", "jsx_self_closing_element":
		if name, ok := parent.ChildByFieldName("name"); ok && name.Equal(node) {
			// Intrinsics start with a lowercase ASCII letter or use a custom-element dash.
			name := webIdentifierText(node.Text(source))
			return name != "" && (name[0] < 'a' || name[0] > 'z') && !strings.Contains(name, "-")
		}
	case "jsx_attribute":
		if key, ok := parent.NamedChild(0); ok && key.Equal(node) {
			return false
		}
	case "jsx_namespace_name", "labeled_statement", "break_statement", "continue_statement", "meta_property":
		return false
	}
	return true
}

func webSemanticWrite(kind, field string, inherited bool) bool {
	switch kind {
	case "assignment_expression":
		return field == "left"
	case "for_in_statement":
		return field == "left"
	case "array_pattern", "object_pattern", "rest_pattern", "parenthesized_expression":
		return inherited
	case "assignment_pattern", "object_assignment_pattern":
		return inherited && field == "left"
	case "pair_pattern":
		return inherited && field == "value"
	}
	return false
}

func webUnwrapValue(node transit.Node) transit.Node {
	for syntaxNodeKind(node) == "parenthesized_expression" {
		child, ok := webFirstTypeChild(node)
		if !ok {
			break
		}
		node = child
	}
	return node
}

func (m *webSemanticCollector) selfAssignment(node transit.Node, scope *webValueScope, context string) {
	left, hasLeft := node.ChildByFieldName("left")
	right, hasRight := node.ChildByFieldName("right")
	if !hasLeft || !hasRight || !webHasDirectChild(node, "=") {
		return
	}
	left, right = webUnwrapValue(left), webUnwrapValue(right)
	name := m.identifier(left)
	if name == "" || name != m.identifier(right) {
		if name == "" && left.Kind() == right.Kind() &&
			(left.Kind() == "member_expression" || left.Kind() == "subscript_expression") && m.semanticKey(left) == m.semanticKey(right) {
			m.at(scope.callable).limitRule(SelfAssignment, "web_property_binding_unproven")
		}
		return
	}
	binding := scope.resolve(name, false)
	evidence := m.at(scope.callable)
	if binding == nil || binding.ambiguous || scope.dynamic || binding.scope.dynamic {
		evidence.limitRule(SelfAssignment, "web_binding_unproven")
		return
	}
	if binding.mutable {
		evidence.record(SelfAssignment, webBranchSpan(node), binding.name+":"+binding.context+":"+context, "Both sides resolve to the same mutable local binding")
	}
}

func (m *webSemanticCollector) childContext(node transit.Node, field, outer string) string {
	var guardField string
	switch node.Kind() {
	case "if_statement", "ternary_expression":
		if field == "consequence" || field == "alternative" {
			guardField = "condition"
		}
	case "switch_statement", "switch_case", "switch_default":
		if field == "body" {
			guardField = "value"
		}
	case "labeled_statement":
		if field == "body" {
			guardField = "label"
		}
	}
	if guardField == "" {
		return outer
	}
	var identity string
	if guard, exists := node.ChildByFieldName(guardField); exists {
		identity = m.guardKeys[guard]
		if identity == "" {
			identity = m.semanticKey(guard)
			if m.guardKeys == nil {
				m.guardKeys = make(map[transit.Node]string)
			}
			m.guardKeys[guard] = identity
		}
	}
	return webHashedName([]byte(outer + ":" + node.Kind() + ":" + field + ":" + identity))
}

func (m *webSemanticCollector) booleanComparison(node transit.Node, scope *webValueScope) {
	operator, ok := node.ChildByFieldName("operator")
	if !ok {
		return
	}
	switch operator.Kind() {
	case "==", "!=", "===", "!==":
	default:
		return
	}
	left, hasLeft := node.ChildByFieldName("left")
	right, hasRight := node.ChildByFieldName("right")
	if !hasLeft || !hasRight {
		return
	}
	left, right = webUnwrapValue(left), webUnwrapValue(right)
	operand := left
	if !webBooleanLiteral(right) {
		if !webBooleanLiteral(left) {
			return
		}
		operand = right
	}
	evidence := m.at(scope.callable)
	if m.provenBoolean(operand, scope, 0) || m.narrowedBoolean(node, operand, scope) {
		evidence.record(RedundantBooleanComparison, webBranchSpan(node), m.semanticKey(node), "The operand already evaluates to a Boolean value")
	} else if !m.provenNonBoolean(operand) {
		evidence.limitRule(RedundantBooleanComparison, "web_boolean_operand_unproven")
	}
}

func (m *webSemanticCollector) narrowedBoolean(comparison, operand transit.Node, scope *webValueScope) bool {
	name := m.identifier(operand)
	if name == "" || scope.dynamic {
		return false
	}
	binding := scope.resolve(name, false)
	if binding == nil || binding.ambiguous || binding.scope.dynamic {
		return false
	}
	parent, ok := comparison.Parent()
	for ok && parent.Kind() == "parenthesized_expression" {
		comparison = parent
		parent, ok = comparison.Parent()
	}
	if !ok || parent.Kind() != "binary_expression" {
		return false
	}
	op, _ := parent.ChildByFieldName("operator")
	right, hasRight := parent.ChildByFieldName("right")
	if !hasRight || !right.Equal(comparison) || op.Kind() != "&&" && op.Kind() != "||" {
		return false
	}
	left, _ := parent.ChildByFieldName("left")
	guard := webUnwrapValue(left)
	if guard.Kind() != "binary_expression" {
		return false
	}
	test, _ := guard.ChildByFieldName("operator")
	if op.Kind() == "&&" && test.Kind() != "===" || op.Kind() == "||" && test.Kind() != "!==" {
		return false
	}
	argument, _ := guard.ChildByFieldName("left")
	literal, _ := guard.ChildByFieldName("right")
	argument, literal = webUnwrapValue(argument), webUnwrapValue(literal)
	if argument.Kind() == "string" {
		argument, literal = literal, argument
	}
	if literal.Kind() != "string" || strings.Trim(literal.Text(m.source), `"'`) != "boolean" || argument.Kind() != "unary_expression" {
		return false
	}
	operator, _ := argument.ChildByFieldName("operator")
	value, _ := argument.ChildByFieldName("argument")
	return operator.Kind() == "typeof" && m.identifier(webUnwrapValue(value)) == name
}

func webBooleanLiteral(node transit.Node) bool {
	return node.Kind() == "true" || node.Kind() == "false"
}

func (m *webSemanticCollector) provenBoolean(node transit.Node, scope *webValueScope, depth int) bool {
	if depth >= 24 || !m.consume() {
		return false
	}
	if webBooleanLiteral(node) {
		return true
	}
	switch node.Kind() {
	case "as_expression", "satisfies_expression", "type_assertion", "non_null_expression", "parenthesized_expression":
		value, _ := webChainReceivers(node)
		return m.provenBoolean(value, scope, depth+1)
	case "unary_expression":
		operator, ok := node.ChildByFieldName("operator")
		return ok && operator.Kind() == "!"
	case "binary_expression":
		operator, ok := node.ChildByFieldName("operator")
		if !ok {
			return false
		}
		switch operator.Kind() {
		case "==", "!=", "===", "!==", "<", ">", "<=", ">=", "in", "instanceof":
			return true
		case "&&", "||", "??":
			left, _ := node.ChildByFieldName("left")
			right, _ := node.ChildByFieldName("right")
			return m.provenBoolean(left, scope, depth+1) && m.provenBoolean(right, scope, depth+1)
		}
	case "ternary_expression":
		left, _ := node.ChildByFieldName("consequence")
		right, _ := node.ChildByFieldName("alternative")
		return m.provenBoolean(left, scope, depth+1) && m.provenBoolean(right, scope, depth+1)
	case "identifier", "undefined":
		binding := scope.resolve(m.identifier(node), false)
		return binding != nil && !binding.ambiguous && !binding.mutable && !scope.dynamic && !binding.scope.dynamic &&
			m.provenBoolean(binding.initializer, binding.scope, depth+1)
	}
	return false
}

func (m *webSemanticCollector) provenNonBoolean(node transit.Node) bool {
	switch node.Kind() {
	case "number", "string", "null", "object", "array", "regex", "template_string", "function_expression", "arrow_function":
		return true
	}
	return false
}

type webCompletion uint8

const (
	webNormal webCompletion = 1 << iota
	webReturns
	webThrows
	webJumps
)

func (m *webSemanticCollector) completion(node transit.Node) webCompletion {
	if node == (transit.Node{}) || !m.consume() {
		return webNormal
	}
	if proof, exists := m.completions[node]; exists {
		return proof
	}
	proof := webNormal
	switch node.Kind() {
	case "return_statement":
		proof = webReturns
	case "throw_statement":
		proof = webThrows
	case "break_statement", "continue_statement":
		proof = webJumps
	case "statement_block":
		for child := range node.NamedChildren() {
			if proof&webNormal == 0 || m.remaining == 0 {
				break
			}
			proof = proof&^webNormal | m.completion(child)
		}
	case "if_statement":
		consequence, _ := node.ChildByFieldName("consequence")
		proof = m.completion(consequence) | m.completion(webElseBranch(node))
	case "try_statement":
		body, _ := node.ChildByFieldName("body")
		proof = m.completion(body)
		if handler, ok := node.ChildByFieldName("handler"); ok {
			catchBody, _ := handler.ChildByFieldName("body")
			proof |= m.completion(catchBody)
		}
		if finalizer, ok := node.ChildByFieldName("finalizer"); ok {
			finalBody, _ := finalizer.ChildByFieldName("body")
			finalProof := m.completion(finalBody)
			if finalProof&webNormal == 0 {
				proof = finalProof
			} else {
				proof |= finalProof &^ webNormal
			}
		}
	}
	m.completions[node] = proof
	return proof
}

func webExecutableStatement(node transit.Node) bool {
	if webTrivia(node.Kind()) {
		return false
	}
	switch node.Kind() {
	case "empty_statement", "function_declaration", "generator_function_declaration", "interface_declaration",
		"type_alias_declaration", "ambient_declaration", "function_signature":
		return false
	case "variable_declaration":
		for declarator := range node.NamedChildren() {
			if _, ok := declarator.ChildByFieldName("value"); ok {
				return true
			}
		}
		return false
	}
	return true
}

func (m *webSemanticCollector) unnecessaryElse(node, parent transit.Node, scope *webValueScope, insideCatchableTry bool) {
	if scope.callable == webFileEvidence || parent.Kind() != "statement_block" {
		return
	}
	consequence, hasConsequence := node.ChildByFieldName("consequence")
	alternative, hasAlternative := node.ChildByFieldName("alternative")
	if !hasConsequence || !hasAlternative || consequence.Kind() != "statement_block" || webElseBranch(node).Kind() != "statement_block" {
		return
	}
	exits := m.completion(consequence)
	if exits&(webNormal|webJumps) == 0 && (!insideCatchableTry || exits&webThrows == 0) {
		m.at(scope.callable).record(UnnecessaryElse, webBranchSpan(alternative), m.semanticKey(node), "The preceding branch exits the function, and the fallback block can retain its scope")
	}
}

func (m *webSemanticCollector) semanticKey(node transit.Node) string {
	const maximumKeyBytes = 4096
	if node.EndByte()-node.StartByte() > maximumKeyBytes {
		return node.Kind() + ":" + strconv.Itoa(node.EndByte()-node.StartByte()) + ":" +
			webHashedName(m.source[node.StartByte():node.StartByte()+maximumKeyBytes])
	}
	digest := sha256.New()
	writeWebSyntax(m.ctx, m.source, node, func(kind, content string) { writeMetricHashToken(digest, kind, content) })
	return hex.EncodeToString(digest.Sum(nil))
}
