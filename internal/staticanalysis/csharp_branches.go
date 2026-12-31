package staticanalysis

import (
	"sort"
	"strings"
	"unicode"

	"github.com/dobbo-ca/gositter"
)

type csharpBranchBinding struct {
	scope    branchSpan
	start    int
	isString bool
}

type csharpBranchBindings struct {
	names          map[string][]csharpBranchBinding
	escaped        map[string]bool
	unknownEscapes bool
}

type csharpTernary struct {
	condition, operator, alternative branchSpan
	node                             gositter.Node
}

type csharpBranchPath struct {
	ternary csharpTernary
	tryBody branchSpan
	pattern branchSpan
	elseIf  bool
}

func (m *csharpMetrics) branchMetrics(parameters gositter.Node, bodies []gositter.Node) branchEvidence {
	var evidence branchEvidence
	if m.reason != "" || m.ctx.Err() != nil {
		return evidence
	}
	scope := csharpBranchSpan(bodies[0])
	for _, body := range bodies[1:] {
		scope.start = min(scope.start, int(body.StartByte()))
		scope.end = max(scope.end, int(body.EndByte()))
	}
	bindings := csharpBranchBindings{names: map[string][]csharpBranchBinding{}, escaped: map[string]bool{}}
	if !parameters.IsNull() {
		for _, parameter := range parameters.NamedChildren(nil) {
			if parameter.Kind() != "parameter" || m.csharpReferenceParameter(parameter) {
				continue
			}
			m.addBranchBinding(&bindings, parameter.ChildByFieldName("name"), parameter.ChildByFieldName("type"), scope, scope.start)
		}
	}
	for _, body := range bodies {
		m.collectBranchBindings(body, "", scope, false, &bindings, 0)
	}
	for _, body := range bodies {
		m.collectBranches(body, &bindings, &evidence, csharpBranchPath{}, 0)
	}
	return evidence
}

func (m *csharpMetrics) csharpReferenceParameter(parameter gositter.Node) bool {
	for _, child := range parameter.NamedChildren(nil) {
		if child.Kind() != "modifier" {
			continue
		}
		for _, modifier := range strings.Fields(m.text(child)) {
			switch modifier {
			case "ref", "in", "out":
				return true
			}
		}
	}
	return false
}

func csharpBranchSpan(node gositter.Node) branchSpan {
	if node.IsNull() {
		return branchSpan{}
	}
	return branchSpan{int(node.StartByte()), int(node.EndByte())}
}

func csharpBranchBoundary(kind string) bool {
	switch kind {
	case "lambda_expression", "anonymous_method_expression", "local_function_statement", "class_declaration",
		"struct_declaration", "record_declaration", "interface_declaration", "enum_declaration":
		return true
	}
	return false
}

func csharpBranchIdentifier(spelling string) string {
	return strings.Map(func(char rune) rune {
		if unicode.Is(unicode.Cf, char) {
			return -1
		}
		return char
	}, strings.TrimPrefix(spelling, "@"))
}

func (m *csharpMetrics) addBranchBinding(bindings *csharpBranchBindings, name, declaredType gositter.Node, scope branchSpan, start int) {
	if csharpKind(name) != "identifier" || csharpKind(declaredType) != "predefined_type" {
		return
	}
	typ := m.text(declaredType)
	switch typ {
	case "bool", "byte", "sbyte", "short", "ushort", "int", "uint", "long", "ulong", "nint", "nuint", "char",
		"float", "double", "decimal", "string":
		key := csharpBranchIdentifier(m.text(name))
		bindings.names[key] = append(bindings.names[key], csharpBranchBinding{scope: scope, start: start, isString: typ == "string"})
	}
}

func (m *csharpMetrics) collectBranchBindings(node gositter.Node, parent string, scope branchSpan, escapes bool, bindings *csharpBranchBindings, depth int) {
	if depth > maxCSharpTreeDepth || m.ctx.Err() != nil {
		return
	}
	kind := node.Kind()
	if kind == "comment" || strings.HasPrefix(kind, "preproc_") {
		return
	}
	escapes = escapes || csharpBranchBoundary(kind)
	switch kind {
	case "block":
		scope = csharpBranchSpan(node)
	case "local_declaration_statement":
		if !escapes && (parent == "block" || parent == "global_statement") {
			declaration := csharpChild(node, "variable_declaration")
			if declaration.IsNull() {
				break
			}
			declaredType := declaration.ChildByFieldName("type")
			for _, child := range declaration.NamedChildren(nil) {
				if child.Kind() == "variable_declarator" {
					m.addBranchBinding(bindings, child.ChildByFieldName("name"), declaredType, scope, int(child.EndByte()))
				}
			}
		}
	case "ref_expression", "makeref_expression", "fixed_statement":
		escapes = true
	case "prefix_unary_expression", "argument":
		for _, child := range node.Children(nil) {
			switch child.Kind() {
			case "&", "ref", "out", "in":
				escapes = true
			}
		}
	case "identifier":
		if escapes {
			name := m.text(node)
			bindings.escaped[csharpBranchIdentifier(name)] = true
			bindings.unknownEscapes = bindings.unknownEscapes || strings.Contains(name, `\`)
		}
		return
	}
	for _, child := range node.NamedChildren(nil) {
		m.collectBranchBindings(child, kind, scope, escapes, bindings, depth+1)
	}
}

func (m *csharpMetrics) stableBranchCondition(node gositter.Node, bindings *csharpBranchBindings, allowString bool, depth int) bool {
	if depth > maxCSharpTreeDepth || m.ctx.Err() != nil {
		return false
	}
	switch csharpKind(node) {
	case "identifier":
		name := csharpBranchIdentifier(m.text(node))
		if bindings.unknownEscapes || bindings.escaped[name] || strings.Contains(name, `\`) {
			return false
		}
		at := int(node.StartByte())
		declarations := bindings.names[name]
		index := sort.Search(len(declarations), func(i int) bool { return declarations[i].start > at }) - 1
		if index >= 0 {
			binding := declarations[index]
			return binding.scope.start <= at && at < binding.scope.end && (allowString || !binding.isString)
		}
	case "boolean_literal", "integer_literal", "real_literal", "character_literal":
		return true
	case "string_literal", "verbatim_string_literal", "raw_string_literal":
		return allowString
	case "parenthesized_expression":
		for _, child := range node.NamedChildren(nil) {
			if child.Kind() != "comment" {
				return m.stableBranchCondition(child, bindings, allowString, depth+1)
			}
		}
	case "prefix_unary_expression":
		var operand gositter.Node
		for _, child := range node.Children(nil) {
			switch child.Kind() {
			case "!", "~", "+", "-", "comment":
			default:
				if !child.IsNamed() || !operand.IsNull() {
					return false
				}
				operand = child
			}
		}
		return m.stableBranchCondition(operand, bindings, false, depth+1)
	case "binary_expression":
		switch csharpKind(node.ChildByFieldName("operator")) {
		case "+":
			// Mixed numeric and string concatenation can use the current culture.
			allowString = false
		case "&&", "||", "&", "|", "^", "==", "!=", "<", "<=", ">", ">=", "-", "*", "/", "%", "<<", ">>", ">>>":
		default:
			return false
		}
		return m.stableBranchCondition(node.ChildByFieldName("left"), bindings, allowString, depth+1) &&
			m.stableBranchCondition(node.ChildByFieldName("right"), bindings, allowString, depth+1)
	}
	return false
}

func (m *csharpMetrics) collectBranches(node gositter.Node, bindings *csharpBranchBindings, evidence *branchEvidence, path csharpBranchPath, depth int) {
	if depth > maxCSharpTreeDepth || m.ctx.Err() != nil || evidence.limited {
		return
	}
	kind := node.Kind()
	if csharpBranchBoundary(kind) || kind == "comment" || strings.HasPrefix(kind, "preproc_") {
		return
	}
	var alternative, pattern gositter.Node
	var tryBody branchSpan
	switch kind {
	case "if_statement":
		alternative = node.ChildByFieldName("alternative")
		if !path.elseIf {
			evidence.ifChain(m.csharpIfArms(node, bindings))
		}
	case "switch_statement", "switch_expression":
		selector, arms := m.csharpSwitchArms(node)
		evidence.switchCases(selector, arms)
	case "try_statement":
		tryBody = csharpBranchSpan(node.ChildByFieldName("body"))
	case "catch_clause":
		body := node.ChildByFieldName("body")
		if csharpEmptyBranch(body) {
			evidence.emptyCatch(branchSpan{int(node.StartByte()), int(body.StartByte())}, csharpBranchSpan(body), path.tryBody)
		}
	case "is_pattern_expression":
		pattern = node.ChildByFieldName("pattern")
	case "conditional_expression":
		condition := csharpBranchSpan(node.ChildByFieldName("condition"))
		span := csharpBranchSpan(node)
		if path.pattern.valid() && condition.valid() {
			// The grammar can attach an unparenthesized ternary to the last pattern operand.
			condition.start, span.start = path.pattern.start, path.pattern.start
		}
		for _, child := range node.Children(nil) {
			if child.Kind() == "?" && condition.valid() {
				if outer := path.ternary; outer.operator.valid() {
					evidence.nestedTernary(outer.condition, condition, outer.operator, span, outer.alternative, csharpTernaryActions(outer.node, node))
				}
				path.ternary = csharpTernary{condition: condition, operator: csharpBranchSpan(child), alternative: csharpBranchSpan(node.ChildByFieldName("alternative")), node: node}
				break
			}
		}
	}
	for _, child := range node.NamedChildren(nil) {
		childPath := csharpBranchPath{
			ternary: path.ternary, tryBody: tryBody, elseIf: !alternative.IsNull() && child.Equals(alternative),
		}
		if !pattern.IsNull() && child.Equals(pattern) {
			childPath.pattern = csharpBranchSpan(node)
		} else if path.pattern.valid() && int(child.EndByte()) == path.pattern.end {
			switch kind {
			case "and_pattern", "or_pattern", "negated_pattern", "relational_pattern", "constant_pattern":
				childPath.pattern = path.pattern
			}
		}
		m.collectBranches(child, bindings, evidence, childPath, depth+1)
	}
}

func (m *csharpMetrics) csharpIfArms(node gositter.Node, bindings *csharpBranchBindings) []branchArm {
	var arms []branchArm
	for csharpKind(node) == "if_statement" && m.ctx.Err() == nil {
		condition := node.ChildByFieldName("condition")
		body := node.ChildByFieldName("consequence")
		arms = append(arms, branchArm{
			condition: csharpBranchSpan(condition), body: csharpBranchSpan(body),
			stable: m.stableBranchCondition(condition, bindings, true, 0), empty: csharpEmptyBranch(body),
		})
		node = node.ChildByFieldName("alternative")
	}
	if !node.IsNull() {
		arms = append(arms, branchArm{body: csharpBranchSpan(node), empty: csharpEmptyBranch(node)})
	}
	return arms
}

func csharpEmptyBranch(node gositter.Node) bool {
	switch csharpKind(node) {
	case "empty_statement":
		return true
	case "block":
		for _, child := range node.NamedChildren(nil) {
			if child.Kind() != "comment" && !strings.HasPrefix(child.Kind(), "preproc_") && !csharpEmptyBranch(child) {
				return false
			}
		}
		return true
	}
	return false
}

func (m *csharpMetrics) csharpSwitchArms(node gositter.Node) (branchSpan, []branchArm) {
	var arms []branchArm
	if node.Kind() == "switch_expression" {
		var selector branchSpan
		for _, child := range node.NamedChildren(nil) {
			switch child.Kind() {
			case "switch_expression_arm":
				afterArrow := false
				for _, part := range child.Children(nil) {
					if part.Kind() == "=>" {
						afterArrow = true
					} else if afterArrow && part.IsNamed() && part.Kind() != "comment" {
						arms = append(arms, branchArm{
							condition: branchSpan{int(child.StartByte()), int(part.StartByte())}, body: csharpBranchSpan(part),
						})
						break
					}
				}
			case "comment":
			default:
				if !selector.valid() {
					selector = csharpBranchSpan(child)
				}
			}
		}
		return selector, arms
	}
	body := node.ChildByFieldName("body")
	if body.IsNull() {
		return branchSpan{}, nil
	}
	firstLabel := -1
	for _, section := range body.NamedChildren(nil) {
		if section.Kind() != "switch_section" || m.ctx.Err() != nil {
			continue
		}
		if firstLabel < 0 {
			firstLabel = int(section.StartByte())
		}
		var first, last gositter.Node
		afterLabel := false
		jumps := false
		for _, child := range section.Children(nil) {
			switch child.Kind() {
			case ":":
				first, last = gositter.Node{}, gositter.Node{}
				afterLabel = true
			case "comment":
			default:
				if !afterLabel || !child.IsNamed() {
					continue
				}
				if first.IsNull() {
					first = child
				}
				last = child
				jumps = jumps || m.csharpBranchJumps(child)
			}
		}
		if !first.IsNull() {
			arms = append(arms, branchArm{
				condition: branchSpan{firstLabel, int(first.StartByte())}, body: branchSpan{int(first.StartByte()), int(last.EndByte())},
				fallsThrough: jumps || !csharpBranchExits(last),
			})
			firstLabel = -1
		}
	}
	return csharpBranchSpan(node.ChildByFieldName("value")), arms
}

func csharpBranchExits(node gositter.Node) bool {
	switch csharpKind(node) {
	case "break_statement", "continue_statement", "return_statement", "throw_statement":
		return true
	case "yield_statement":
		for _, child := range node.Children(nil) {
			if child.Kind() == "break" {
				return true
			}
		}
	case "block":
		children := node.NamedChildren(nil)
		for i := len(children) - 1; i >= 0; i-- {
			if children[i].Kind() != "comment" {
				return csharpBranchExits(children[i])
			}
		}
	case "if_statement":
		return csharpBranchExits(node.ChildByFieldName("consequence")) && csharpBranchExits(node.ChildByFieldName("alternative"))
	case "try_statement":
		for _, child := range node.NamedChildren(nil) {
			if child.Kind() == "catch_clause" {
				return false
			}
		}
		return csharpBranchExits(node.ChildByFieldName("body"))
	}
	return false
}

func (m *csharpMetrics) csharpBranchJumps(node gositter.Node) bool {
	if m.ctx.Err() != nil || csharpBranchBoundary(node.Kind()) {
		return false
	}
	if node.Kind() == "goto_statement" {
		return true
	}
	for _, child := range node.NamedChildren(nil) {
		if m.csharpBranchJumps(child) {
			return true
		}
	}
	return false
}

func (m *csharpMetrics) recordInitializerBranches(node gositter.Node, scope csharpScope) {
	if scope.owner == "" || scope.callable != "" {
		return
	}
	kind := node.Kind()
	var value gositter.Node
	switch kind {
	case "property_declaration":
		value = node.ChildByFieldName("value")
		if csharpKind(value) == "arrow_expression_clause" {
			return
		}
	case "variable_declarator":
		for _, child := range node.NamedChildren(nil) {
			if child.Kind() != "identifier" && child.Kind() != "comment" {
				value = child
			}
		}
	default:
		return
	}
	if value.IsNull() {
		return
	}
	owner := csharpQualified(scope.namespace, scope.owner)
	name := m.codeName(node.ChildByFieldName("name"))
	m.sites = append(m.sites, newBranchRegion(owner, name, kind, "", csharpBranchSpan(value),
		m.branchMetrics(gositter.Node{}, []gositter.Node{value})))
}
