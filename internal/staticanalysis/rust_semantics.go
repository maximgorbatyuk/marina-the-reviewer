package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/xo/transit"
)

const rustSemanticBindingUnavailable = "rust_binding_unproven"

type rustLocalBinding struct {
	name, key       string
	span            branchSpan
	boolType        bool
	read, uncertain bool
	owner           *semanticEvidence
}

type rustSemanticScope struct {
	outer    *rustSemanticScope
	locals   map[string]*rustLocalBinding
	imports  map[string]*rustSemanticImport
	values   *rustValueScope
	items    *rustValueScope
	types    *rustTypeScope
	module   string
	anchor   string
	children map[string]int
	boundary bool
	opaque   bool
}

func (s *rustSemanticScope) resolve(name string, remaining *int) *rustLocalBinding {
	for ; s != nil; s = s.outer {
		if *remaining == 0 {
			return nil
		}
		*remaining--
		if local := s.locals[name]; local != nil {
			return local
		}
		if s.boundary || s.opaque || s.hidesLocal(name) {
			break
		}
	}
	return nil
}

func (s *rustSemanticScope) hidesLocal(name string) bool {
	return s.items != nil && (s.items.names[name] != rustUnknownValue || s.items.wildcard)
}

type rustSemanticAnalysis struct {
	ctx         context.Context
	source      string
	types       map[branchSpan]*rustTypeScope
	functions   map[int]*semanticEvidence
	file        semanticEvidence
	locals      []*rustLocalBinding
	imports     []*rustSemanticImport
	modules     map[string]*rustSemanticScope
	known       map[string]string
	external    bool
	macro       bool
	left, bytes int
}

type rustSemanticFrame struct {
	scope         *rustSemanticScope
	evidence      *semanticEvidence
	loops         int
	conditional   bool
	statementOnly bool
	escape        *bool
}

type rustSemanticExit uint8

const (
	rustSemanticFallsThrough rustSemanticExit = iota
	rustSemanticExitsBlock
	rustSemanticExitsFunction
)

func rustSemanticProof(ctx context.Context, source string, root transit.Node, types map[branchSpan]*rustTypeScope) (map[int]*semanticEvidence, semanticEvidence) {
	c := rustSemanticAnalysis{ctx: ctx, source: source, types: types, functions: map[int]*semanticEvidence{},
		left: maxTreeNodes, bytes: 1 << 20, modules: map[string]*rustSemanticScope{}, known: map[string]string{}}
	c.indexRustImportTargets(root, "")
	c.visit(root, rustSemanticFrame{})
	for _, local := range c.locals {
		if ctx.Err() != nil || c.left == 0 {
			break
		}
		if local.read {
			continue
		}
		if local.uncertain {
			local.owner.limitRule(UnusedVariable, rustSemanticBindingUnavailable)
		} else if !strings.HasPrefix(local.name, "_") {
			local.owner.record(UnusedVariable, local.span, local.key, "The local binding has no reading reference, including in closures")
		}
	}
	if c.left != 0 {
		c.finishRustImports()
	}
	if c.left == 0 {
		for _, evidence := range c.functions {
			for _, id := range []RuleID{UnreachableCode, SelfAssignment, UnusedVariable, RedundantBooleanComparison, UnnecessaryElse} {
				evidence.limitRule(id, "semantic_comparison_limit")
			}
		}
		c.file.limitRule(UnusedImport, "semantic_comparison_limit")
	}
	return c.functions, c.file
}

func (c *rustSemanticAnalysis) visit(node transit.Node, frame rustSemanticFrame) rustSemanticExit {
	if node == (transit.Node{}) || c.ctx.Err() != nil || c.left == 0 {
		return rustSemanticFallsThrough
	}
	c.left--
	kind := node.Kind()
	if rustComment(kind) {
		return rustSemanticFallsThrough
	}
	if rustMacro(kind) {
		if kind == "macro_invocation" || kind == "macro_definition" {
			c.opaque(frame)
		}
		return rustSemanticFallsThrough
	}
	if rustCallable(kind) {
		c.callable(node, frame)
		return rustSemanticFallsThrough
	}
	switch kind {
	case "source_file", "block", "declaration_list":
		return c.block(node, frame, kind == "source_file")
	case "mod_item":
		if body, ok := node.ChildByFieldName("body"); ok {
			name, _ := node.ChildByFieldName("name")
			module := &rustSemanticScope{module: rustQualifiedName(frame.scope.module, rustName(c.source, name)), types: c.types[rustBranchSpan(body)]}
			c.block(body, rustSemanticFrame{scope: module, conditional: frame.conditional}, true)
		}
		return rustSemanticFallsThrough
	case "let_declaration":
		value, _ := node.ChildByFieldName("value")
		pattern, _ := node.ChildByFieldName("pattern")
		annotation, _ := node.ChildByFieldName("type")
		alternative, _ := node.ChildByFieldName("alternative")
		c.visit(annotation, frame)
		exit := c.visit(value, frame)
		if alternative != (transit.Node{}) {
			c.visit(alternative, frame)
		}
		proof := c.boolType(annotation, frame.scope)
		if annotation == (transit.Node{}) {
			proof = c.boolean(value, frame.scope, 0)
		}
		c.pattern(pattern, frame, alternative == (transit.Node{}) || rustSemanticKind(rustFirstNamed(node)) == "mutable_specifier", proof, true)
		return exit
	case "identifier", "type_identifier", "shorthand_field_initializer":
		c.readName(rustName(c.source, node), frame, kind == "type_identifier")
		return rustSemanticFallsThrough
	case "scoped_identifier", "scoped_type_identifier":
		c.readQualified(node, frame)
		return rustSemanticFallsThrough
	case "attribute_item", "inner_attribute_item":
		if rustOpaqueAttribute(c.source, node) {
			c.opaque(frame)
		}
		return rustSemanticFallsThrough
	case "use_declaration", "field_identifier", "label":
		return rustSemanticFallsThrough
	case "assignment_expression":
		c.assignment(node, frame)
		return rustSemanticFallsThrough
	case "binary_expression":
		c.comparison(node, frame)
	case "if_expression":
		return c.conditional(node, frame)
	case "for_expression", "while_expression", "loop_expression":
		c.loop(node, frame)
		return rustSemanticFallsThrough
	case "match_arm":
		c.matchArm(node, frame)
		return rustSemanticFallsThrough
	case "return_expression", "break_expression", "continue_expression":
		return c.terminal(node, frame)
	case "const_block", "const_item", "static_item":
		// Item initializers can see surrounding imports but are not part of the current callable flow.
		frame.evidence, frame.loops = nil, 0
	}
	statement := kind == "expression_statement" && frame.statementOnly
	for child, gated := range rustBranchChildren(c.ctx, c.source, node, frame.conditional) {
		inner := frame
		inner.conditional, inner.statementOnly = gated, statement
		exit := c.visit(child, inner)
		if kind == "expression_statement" || kind == "unsafe_block" || kind == "parenthesized_expression" {
			return exit
		}
	}
	return rustSemanticFallsThrough
}

func (c *rustSemanticAnalysis) opaque(frame rustSemanticFrame) {
	c.macro = true
	for scope := frame.scope; scope != nil; scope = scope.outer {
		for _, local := range scope.locals {
			if c.left == 0 {
				return
			}
			c.left--
			local.uncertain = true
		}
		if scope.boundary {
			break
		}
	}
}

func rustOpaqueAttribute(source string, node transit.Node) bool {
	name := rustName(source, rustFirstNamed(rustFirstNamed(node)))
	switch name {
	case "", "allow", "warn", "deny", "forbid", "expect", "cfg", "doc", "inline", "cold", "must_use", "test", "ignore",
		"non_exhaustive", "repr", "path", "no_mangle", "export_name", "macro_export", "deprecated":
		return false
	}
	return true
}

func (c *rustSemanticAnalysis) childScope(node transit.Node, outer *rustSemanticScope, anchor string) *rustSemanticScope {
	scope := &rustSemanticScope{outer: outer, locals: map[string]*rustLocalBinding{}, imports: map[string]*rustSemanticImport{}, anchor: anchor}
	if outer != nil {
		scope.module, scope.values, scope.types = outer.module, outer.values, outer.types
		scope.opaque = outer.opaque
		// Content edits in one sibling must not rename another sibling's lexical bindings.
		if outer.children == nil {
			outer.children = map[string]int{}
		}
		ordinal := outer.children[anchor]
		outer.children[anchor]++
		digest := sha256.Sum256([]byte(outer.anchor + "\x00" + anchor + "\x00" + strconv.Itoa(ordinal)))
		scope.anchor = hex.EncodeToString(digest[:])
	}
	if types := c.types[rustBranchSpan(node)]; types != nil {
		scope.types = types
	}
	return scope
}

func (c *rustSemanticAnalysis) callable(node transit.Node, frame rustSemanticFrame) {
	body, ok := node.ChildByFieldName("body")
	if !ok && node.Kind() == "async_block" {
		body = rustFirstNamed(node)
	}
	if body == (transit.Node{}) {
		return
	}
	evidence := &semanticEvidence{}
	c.functions[node.StartByte()] = evidence
	local := rustSemanticFrame{scope: c.childScope(node, frame.scope, "function"), evidence: evidence, conditional: frame.conditional}
	local.scope.anchor = "function"
	local.scope.boundary = node.Kind() == "function_item"
	if parameters, exists := node.ChildByFieldName("parameters"); exists {
		for parameter, gated := range rustBranchChildren(c.ctx, c.source, parameters, local.conditional) {
			binding := local
			binding.conditional = gated
			pattern, _ := parameter.ChildByFieldName("pattern")
			if parameter.Kind() == "identifier" {
				pattern = parameter
			}
			annotation, _ := parameter.ChildByFieldName("type")
			c.visit(annotation, binding)
			c.pattern(pattern, binding, true, c.boolType(annotation, binding.scope), false)
		}
	}
	if output, ok := node.ChildByFieldName("return_type"); ok {
		c.visit(output, local)
	}
	c.visit(body, local)
}

func (c *rustSemanticAnalysis) block(node transit.Node, frame rustSemanticFrame, module bool) rustSemanticExit {
	frame.scope = c.childScope(node, frame.scope, node.Kind())
	inheritedValues := frame.scope.values
	frame.scope.values = rustBlockValueScope(c.ctx, c.source, node, inheritedValues)
	if frame.scope.values != inheritedValues {
		frame.scope.items = frame.scope.values
	}
	if module {
		c.modules[frame.scope.module] = frame.scope
	}
	c.declareRustImports(node, frame)
	end := node.EndByte()
	last := transit.Node{}
	for child := range node.NamedChildren() {
		if child.Kind() == "macro_invocation" || child.Kind() == "expression_statement" && rustSemanticKind(rustFirstNamed(child)) == "macro_invocation" ||
			child.Kind() == "attribute_item" && rustOpaqueAttribute(c.source, child) {
			frame.scope.opaque = true
		}
		if child.Kind() != "attribute_item" && child.Kind() != "inner_attribute_item" && !rustComment(child.Kind()) {
			last = child
		}
	}
	var exit rustSemanticExit
	var terminalKey string
	for child, gated := range rustBranchChildren(c.ctx, c.source, node, frame.conditional) {
		if c.left == 0 || c.ctx.Err() != nil {
			break
		}
		inner := frame
		inner.conditional = gated
		inner.statementOnly = child.Kind() == "expression_statement" && (!child.Equal(last) || strings.HasSuffix(strings.TrimSpace(c.source[child.StartByte():child.EndByte()]), ";"))
		if exit != rustSemanticFallsThrough && frame.evidence != nil && child.EndByte() < end && rustExecutableStatement(child.Kind()) {
			if gated {
				frame.evidence.limitRule(UnreachableCode, rustConditionalCompilation)
			} else if key := c.key(child, frame.evidence, UnreachableCode); key != "" {
				frame.evidence.record(UnreachableCode, rustBranchSpan(child), terminalKey+":"+key, "A preceding statement always exits before this instruction")
			}
		}
		next := c.visit(child, inner)
		if exit == rustSemanticFallsThrough && next != rustSemanticFallsThrough {
			exit = next
			if frame.evidence != nil {
				terminalKey = c.key(child, frame.evidence, UnreachableCode)
			}
		}
	}
	if rustBlockLabel(c.source, node) != "" && exit == rustSemanticExitsBlock {
		return rustSemanticFallsThrough
	}
	return exit
}

func rustExecutableStatement(kind string) bool {
	switch kind {
	case "let_declaration", "expression_statement", "identifier", "scoped_identifier", "boolean_literal", "integer_literal", "string_literal",
		"binary_expression", "call_expression", "return_expression", "break_expression", "continue_expression", "if_expression", "block":
		return true
	}
	return false
}

func (c *rustSemanticAnalysis) pattern(node transit.Node, frame rustSemanticFrame, bare, boolProof, candidate bool) {
	if frame.scope == nil || node == (transit.Node{}) || c.ctx.Err() != nil || c.left == 0 {
		return
	}
	c.left--
	switch node.Kind() {
	case "identifier", "shorthand_field_identifier":
		name := rustName(c.source, node)
		if name == "" || name == "_" {
			return
		}
		bound := frame.scope.values.lookup(name)
		if bound == rustUnitValue && node.Kind() == "identifier" {
			c.readName(name, frame, false)
			return
		}
		if bound == rustUnresolvedValue && node.Kind() == "identifier" && c.readPatternImport(name, frame) {
			return
		}
		uncertain := frame.conditional || frame.scope.opaque || !bare || bound == rustUnresolvedValue
		if uncertain {
			if old := frame.scope.resolve(name, &c.left); old != nil {
				old.uncertain = true
			}
		}
		local := &rustLocalBinding{name: name, key: frame.scope.anchor + ":" + name, span: rustBranchSpan(node),
			boolType: boolProof && !uncertain, uncertain: uncertain, owner: frame.evidence}
		frame.scope.locals[name] = local
		if candidate && frame.evidence != nil && !strings.HasPrefix(name, "_") {
			c.locals = append(c.locals, local)
		}
	case "ref_pattern", "mut_pattern", "tuple_pattern", "tuple_struct_pattern", "slice_pattern", "reference_pattern", "struct_pattern", "field_pattern", "captured_pattern", "or_pattern":
		typ, _ := node.ChildByFieldName("type")
		kind := node.Kind()
		if typ != (transit.Node{}) {
			c.readPatternPath(typ, frame)
		}
		for child := range node.NamedChildren() {
			if child.Equal(typ) || child.Kind() == "field_identifier" {
				continue
			}
			c.pattern(child, frame, kind == "ref_pattern" || kind == "mut_pattern" || child.Kind() == "shorthand_field_identifier" ||
				bare && kind != "or_pattern", false, candidate && kind != "or_pattern")
		}
	case "scoped_identifier", "scoped_type_identifier":
		c.readQualified(node, frame)
	case "range_pattern":
		for child := range node.NamedChildren() {
			c.readPatternPath(child, frame)
		}
	}
}

func (c *rustSemanticAnalysis) assignment(node transit.Node, frame rustSemanticFrame) {
	left, _ := node.ChildByFieldName("left")
	right, _ := node.ChildByFieldName("right")
	left, right = rustWithoutParens(left), rustWithoutParens(right)
	if rustSemanticKind(left) != "identifier" {
		c.visit(left, frame)
	}
	c.visit(right, frame)
	if frame.evidence == nil || left == (transit.Node{}) || right == (transit.Node{}) || c.source[left.StartByte():left.EndByte()] != c.source[right.StartByte():right.EndByte()] {
		return
	}
	binding := frame.scope.resolve(rustName(c.source, left), &c.left)
	if left.Kind() != "identifier" || binding == nil || binding.uncertain || frame.conditional {
		frame.evidence.limitRule(SelfAssignment, rustSemanticBindingUnavailable)
		return
	}
	frame.evidence.record(SelfAssignment, rustBranchSpan(node), binding.key+":"+frame.scope.anchor, "Both sides of the assignment refer to the same local binding")
}

func rustWithoutParens(node transit.Node) transit.Node {
	for rustSemanticKind(node) == "parenthesized_expression" {
		node = rustFirstNamed(node)
	}
	return node
}

func rustSemanticKind(node transit.Node) string {
	if node == (transit.Node{}) {
		return ""
	}
	return node.Kind()
}

func (c *rustSemanticAnalysis) boolType(node transit.Node, scope *rustSemanticScope) bool {
	if node == (transit.Node{}) || scope == nil || scope.types == nil {
		return false
	}
	name, proved := scope.types.nominal(c.ctx, c.source, node, 0)
	return proved && name == rustPrimitivePrefix+"bool" && node.Kind() != "generic_type"
}

func (c *rustSemanticAnalysis) boolean(node transit.Node, scope *rustSemanticScope, depth int) bool {
	if depth >= 48 || node == (transit.Node{}) || c.ctx.Err() != nil {
		return false
	}
	node = rustWithoutParens(node)
	switch node.Kind() {
	case "boolean_literal":
		return true
	case "identifier":
		local := scope.resolve(rustName(c.source, node), &c.left)
		return local != nil && !local.uncertain && local.boolType
	case "binary_expression":
		if operator, ok := node.ChildByFieldName("operator"); ok {
			switch operator.Kind() {
			case "==", "!=", "<", "<=", ">", ">=":
				return true
			case "||", "&&":
				left, _ := node.ChildByFieldName("left")
				right, _ := node.ChildByFieldName("right")
				return c.boolean(left, scope, depth+1) && c.boolean(right, scope, depth+1)
			}
		}
	case "unary_expression":
		if operator, _ := node.Child(0); operator.Kind() == "!" {
			return c.boolean(rustFirstNamed(node), scope, depth+1)
		}
	}
	return false
}

func (c *rustSemanticAnalysis) comparison(node transit.Node, frame rustSemanticFrame) {
	if frame.evidence == nil {
		return
	}
	operator, _ := node.ChildByFieldName("operator")
	if operator.Kind() != "==" && operator.Kind() != "!=" {
		return
	}
	left, _ := node.ChildByFieldName("left")
	right, _ := node.ChildByFieldName("right")
	if rustSemanticKind(rustWithoutParens(right)) != "boolean_literal" {
		left, right = right, left
	}
	if rustSemanticKind(rustWithoutParens(right)) != "boolean_literal" {
		return
	}
	if frame.conditional || !c.boolean(left, frame.scope, 0) {
		frame.evidence.limitRule(RedundantBooleanComparison, "rust_boolean_type_unproven")
		return
	}
	if key := c.key(node, frame.evidence, RedundantBooleanComparison); key != "" {
		frame.evidence.record(RedundantBooleanComparison, rustBranchSpan(node), key, "A value of type bool is compared to a boolean literal")
	}
}

func (c *rustSemanticAnalysis) conditional(node transit.Node, frame rustSemanticFrame) rustSemanticExit {
	condition, _ := node.ChildByFieldName("condition")
	consequence, _ := node.ChildByFieldName("consequence")
	alternative, _ := node.ChildByFieldName("alternative")
	then := frame
	then.scope = c.childScope(consequence, frame.scope, c.scopeAnchor(condition, "if"))
	then.statementOnly = false
	c.letConditions(condition, then)
	left := c.visit(consequence, then)
	if alternative == (transit.Node{}) {
		return rustSemanticFallsThrough
	}
	other := frame
	other.scope = c.childScope(alternative, frame.scope, c.scopeAnchor(condition, "else"))
	other.statementOnly = false
	block := rustFirstNamed(alternative)
	right := c.visit(block, other)
	if left == rustSemanticExitsFunction && rustSemanticKind(block) == "block" && frame.statementOnly && frame.evidence != nil {
		if frame.conditional || !c.stableBooleanCondition(condition, frame.scope, 0) {
			frame.evidence.limitRule(UnnecessaryElse, "rust_else_scope_unproven")
		} else if key := c.key(condition, frame.evidence, UnnecessaryElse); key != "" {
			start := alternative.StartByte()
			frame.evidence.record(UnnecessaryElse, branchSpan{start, start + len("else")}, key, "The if branch always returns, so the else body can run as a separate block")
		}
	}
	return min(left, right)
}

func (c *rustSemanticAnalysis) stableBooleanCondition(node transit.Node, scope *rustSemanticScope, depth int) bool {
	if node == (transit.Node{}) || depth >= 48 || c.ctx.Err() != nil {
		return false
	}
	node = rustWithoutParens(node)
	switch rustSemanticKind(node) {
	case "identifier", "boolean_literal":
		return c.boolean(node, scope, depth)
	case "unary_expression":
		op, _ := node.Child(0)
		return op.Kind() == "!" && c.stableBooleanCondition(rustFirstNamed(node), scope, depth+1)
	case "binary_expression":
		operator, _ := node.ChildByFieldName("operator")
		switch operator.Kind() {
		case "==", "!=", "&&", "||":
			left, _ := node.ChildByFieldName("left")
			right, _ := node.ChildByFieldName("right")
			return c.stableBooleanCondition(left, scope, depth+1) && c.stableBooleanCondition(right, scope, depth+1)
		}
	}
	return false
}

func (c *rustSemanticAnalysis) letConditions(node transit.Node, frame rustSemanticFrame) {
	switch node.Kind() {
	case "let_condition":
		value, _ := node.ChildByFieldName("value")
		pattern, _ := node.ChildByFieldName("pattern")
		c.visit(value, frame)
		c.pattern(pattern, frame, false, false, true)
	case "let_chain":
		for child := range node.NamedChildren() {
			c.letConditions(child, frame)
		}
	default:
		c.visit(node, frame)
	}
}

func (c *rustSemanticAnalysis) loop(node transit.Node, frame rustSemanticFrame) {
	body, _ := node.ChildByFieldName("body")
	inner := frame
	inner.scope = c.childScope(body, frame.scope, node.Kind())
	inner.loops++
	inner.statementOnly = false
	if node.Kind() == "for_expression" {
		value, _ := node.ChildByFieldName("value")
		pattern, _ := node.ChildByFieldName("pattern")
		c.visit(value, frame)
		c.pattern(pattern, inner, true, false, true)
	} else if condition, ok := node.ChildByFieldName("condition"); ok {
		c.letConditions(condition, inner)
	}
	c.visit(body, inner)
}

func (c *rustSemanticAnalysis) matchArm(node transit.Node, frame rustSemanticFrame) {
	pattern, _ := node.ChildByFieldName("pattern")
	value, _ := node.ChildByFieldName("value")
	frame.scope = c.childScope(node, frame.scope, c.scopeAnchor(pattern, "match"))
	c.pattern(rustFirstNamed(pattern), frame, false, false, true)
	if condition, ok := pattern.ChildByFieldName("condition"); ok {
		c.visit(condition, frame)
	}
	c.visit(value, frame)
}

func (c *rustSemanticAnalysis) terminal(node transit.Node, frame rustSemanticFrame) rustSemanticExit {
	returns := node.Kind() == "return_expression"
	var escape bool
	for child, gated := range rustBranchChildren(c.ctx, c.source, node, frame.conditional) {
		inner := frame
		inner.conditional = gated
		if returns {
			inner.escape = &escape
		}
		c.visit(child, inner)
	}
	if frame.escape != nil && (!returns || escape) {
		*frame.escape = true
	}
	if frame.evidence == nil {
		return rustSemanticFallsThrough
	}
	if frame.conditional {
		frame.evidence.limitRule(UnreachableCode, rustConditionalCompilation)
		return rustSemanticFallsThrough
	}
	if returns && !escape {
		return rustSemanticExitsFunction
	}
	if returns {
		return rustSemanticExitsBlock
	}
	if rustSemanticKind(rustFirstNamed(node)) == "label" || frame.loops == 0 {
		frame.evidence.limitRule(UnreachableCode, "rust_jump_target_unproven")
		return rustSemanticFallsThrough
	}
	return rustSemanticExitsBlock
}

func (c *rustSemanticAnalysis) scopeAnchor(node transit.Node, kind string) string {
	if node == (transit.Node{}) || node.EndByte()-node.StartByte() > 256 {
		return kind
	}
	return kind + ":" + rustTypeText(c.ctx, c.source, node)
}

func (c *rustSemanticAnalysis) key(node transit.Node, evidence *semanticEvidence, rule RuleID) string {
	length := node.EndByte() - node.StartByte()
	if length < 0 || length > 4096 || length > c.bytes {
		evidence.limitRule(rule, "semantic_comparison_limit")
		return ""
	}
	c.bytes -= length
	return rustTypeText(c.ctx, c.source, node)
}
