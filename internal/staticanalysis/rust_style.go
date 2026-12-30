package staticanalysis

import (
	"context"
	"strings"

	"github.com/xo/transit"
)

type rustStyleScope struct {
	values                                               *rustValueScope
	traitBody                                            transit.Node
	negatedLiteral                                       transit.Node
	executable, constants, test, external, gated, opaque bool
}

type rustStyleCollector struct {
	ctx      context.Context
	source   string
	evidence styleEvidence
}

func rustStyleEvidence(ctx context.Context, source string, root transit.Node) styleEvidence {
	collector := rustStyleCollector{ctx: ctx, source: source}
	collector.visit(root, transit.Node{}, rustStyleScope{})
	return collector.evidence
}

func (c *rustStyleCollector) visit(node, parent transit.Node, scope rustStyleScope) {
	if c.ctx.Err() != nil {
		return
	}
	kind := node.Kind()
	if rustComment(kind) {
		if kind != "shebang" {
			c.comment(node, false)
		}
		return
	}
	if rustMacro(kind) {
		c.macro(node, scope)
		return
	}

	switch kind {
	case "source_file", "block", "declaration_list":
		scope.values = rustBlockValueScope(c.ctx, c.source, node, scope.values)
	case "mod_item":
		scope.values = nil
	case "foreign_mod_item":
		scope.external = true
	case "impl_item":
		scope.traitBody = transit.Node{}
		if _, hasTrait := node.ChildByFieldName("trait"); hasTrait {
			scope.traitBody, _ = node.ChildByFieldName("body")
		}
	case "enum_variant", "const_item", "static_item", "const_block", "const_parameter", "array_type", "type_arguments":
		scope.constants = true
	}
	if rustCallable(kind) {
		scope.executable = true
	}
	if scope.gated || scope.opaque {
		c.limit(NamingConvention, "rust_style_configuration_unproved")
		if !scope.test && !scope.constants {
			c.limit(MagicNumber, "rust_style_configuration_unproved")
		}
	} else {
		c.declaration(node, parent, scope)
		if scope.executable && !scope.constants && !scope.test {
			switch {
			case kind == "unary_expression" && c.source[node.StartByte()] == '-':
				operand := styleTransitUnparen(styleTransitOperand(node))
				if operand != (transit.Node{}) && rustStyleNumeric(operand.Kind()) {
					c.number(operand, rustBranchSpan(node), true)
					scope.negatedLiteral = operand
				}
			case rustStyleNumeric(kind) && !node.Equal(scope.negatedLiteral):
				c.number(node, rustBranchSpan(node), false)
			}
		}
	}

	pattern, _ := node.ChildByFieldName("pattern")
	length, _ := node.ChildByFieldName("length")
	field := transit.Node{}
	if kind == "field_expression" {
		field, _ = node.ChildByFieldName("field")
	}
	guard := transit.Node{}
	if kind == "match_pattern" {
		guard, _ = node.ChildByFieldName("condition")
	}
	pending := scope
	for child := range node.NamedChildren() {
		switch child.Kind() {
		case "attribute_item":
			c.attribute(child, &pending)
			continue
		case "inner_attribute_item":
			c.attribute(child, &scope)
			c.attribute(child, &pending)
			continue
		}
		active := pending
		if child.Equal(pattern) && child.Kind() != "match_pattern" || child.Equal(length) || child.Equal(field) ||
			kind == "match_pattern" && !child.Equal(guard) {
			active.constants = true
		}
		c.visit(child, node, active)
		if !rustComment(child.Kind()) {
			pending = scope
		}
	}
}

func (c *rustStyleCollector) attribute(node transit.Node, scope *rustStyleScope) {
	attribute := rustFirstNamed(node)
	name := rustName(c.source, rustFirstNamed(attribute))
	switch name {
	case "cfg":
		arguments, _ := attribute.ChildByFieldName("arguments")
		switch rustTypeText(c.ctx, c.source, arguments) {
		case "(test)":
			scope.test = true
		case "(not(test))":
			// This explicitly excludes test compilation.
		default:
			scope.gated = true
		}
	case "cfg_attr":
		scope.gated = true
	case "test", "bench":
		scope.test = true
	case "no_mangle", "export_name", "link_name", "linkage":
		scope.external = true
	case "unsafe":
		arguments, _ := attribute.ChildByFieldName("arguments")
		text := rustTypeText(c.ctx, c.source, arguments)
		if text == "(no_mangle)" || strings.HasPrefix(text, "(export_name=") || strings.HasPrefix(text, "(link_section=") {
			scope.external = true
		} else {
			scope.opaque = true
		}
	case "derive":
		// Deriving a trait does not rename its input declaration.
	default:
		scope.opaque = scope.opaque || rustOpaqueAttribute(c.source, node)
	}
}

func (c *rustStyleCollector) declaration(node, parent transit.Node, scope rustStyleScope) {
	var role styleNameKind
	switch node.Kind() {
	case "struct_item", "enum_item", "union_item", "trait_item", "type_item", "associated_type", "enum_variant":
		role = styleTypeName
	case "function_item", "function_signature_item":
		if rustStyleExternFunction(node) {
			return
		}
		role = styleMethodName
	case "const_item", "const_parameter", "static_item":
		role = styleConstantName
	case "field_declaration":
		role = styleVariableName
	case "let_declaration", "parameter", "for_expression", "let_condition":
		pattern, ok := node.ChildByFieldName("pattern")
		if ok {
			bare := node.Kind() != "let_condition"
			c.binding(pattern, scope.values, bare, false)
		}
		return
	case "identifier":
		if parent.Kind() == "closure_parameters" {
			c.binding(node, scope.values, true, false)
		}
		return
	default:
		return
	}
	if scope.external || (scope.traitBody != (transit.Node{}) && parent.Equal(scope.traitBody)) {
		return
	}
	if name, ok := node.ChildByFieldName("name"); ok {
		c.name(name, role)
	}
}

func rustStyleExternFunction(node transit.Node) bool {
	for child := range node.NamedChildren() {
		if child.Kind() == "function_modifiers" {
			for modifier := range child.NamedChildren() {
				if modifier.Kind() == "extern_modifier" {
					return true
				}
			}
		}
	}
	return false
}

func (c *rustStyleCollector) binding(node transit.Node, values *rustValueScope, bare, explicit bool) {
	if c.ctx.Err() != nil {
		return
	}
	switch node.Kind() {
	case "identifier":
		name := rustName(c.source, node)
		held := values.lookup(name)
		if explicit || (bare && (held == rustUnknownValue || held == rustOtherValue)) {
			c.name(node, styleVariableName)
		}
	case "mut_pattern", "ref_pattern", "captured_pattern":
		if first := rustFirstNamed(node); rustSemanticKind(first) == "mutable_specifier" {
			for child := range node.NamedChildren() {
				if child.Kind() != "mutable_specifier" {
					c.binding(child, values, bare, true)
					break
				}
			}
		} else if first != (transit.Node{}) {
			c.binding(first, values, bare, true)
		}
	case "tuple_pattern", "tuple_struct_pattern", "slice_pattern", "reference_pattern", "struct_pattern", "field_pattern":
		typ, _ := node.ChildByFieldName("type")
		for child := range node.NamedChildren() {
			if !child.Equal(typ) && child.Kind() != "field_identifier" {
				c.binding(child, values, bare, false)
			}
		}
	}
}

func (c *rustStyleCollector) name(node transit.Node, kind styleNameKind) {
	span := rustBranchSpan(node)
	name := rustName(c.source, node)
	if name == "" || name == "_" {
		return
	}
	if len(name) > 256 {
		c.evidence.limit(NamingConvention)
		return
	}
	if span.end-span.start != len(name) {
		span.start = span.end - len(name)
	}
	c.evidence.addName(styleName{span: span, name: name, kind: kind})
}

func rustStyleNumeric(kind string) bool { return kind == "integer_literal" || kind == "float_literal" }

func (c *rustStyleCollector) number(node transit.Node, span branchSpan, negative bool) {
	if span.end-span.start > 256 {
		c.evidence.limit(MagicNumber)
		return
	}
	value := rustNodeText(c.source, node)
	suffixes := []string{"isize", "usize", "i128", "u128", "i64", "u64", "i32", "u32", "i16", "u16", "i8", "u8"}
	if !strings.HasPrefix(value, "0x") && !strings.HasPrefix(value, "0o") && !strings.HasPrefix(value, "0b") {
		// Decimal integers with a float suffix can be integer_literal nodes.
		suffixes = append(suffixes, "f32", "f64")
	}
	for _, suffix := range suffixes {
		if plain, found := strings.CutSuffix(value, suffix); found {
			value = plain
			break
		}
	}
	value = strings.ReplaceAll(value, "_", "")
	if negative {
		value = "-" + value
	}
	c.evidence.addNumber(styleNumber{span: span, value: value})
}

func (c *rustStyleCollector) comment(node transit.Node, todoOnly bool) {
	marker := rustSemanticKind(rustFirstNamed(node))
	span := rustBranchSpan(node)
	if node.Kind() == "line_comment" {
		span.end = span.start + len(strings.TrimRight(rustNodeText(c.source, node), "\r\n"))
	}
	c.evidence.addComment(styleComment{
		span: span, documentation: marker == "inner_doc_comment_marker" || marker == "outer_doc_comment_marker", todoOnly: todoOnly,
	})
}

func (c *rustStyleCollector) macro(node transit.Node, scope rustStyleScope) {
	if c.ctx.Err() != nil {
		return
	}
	switch node.Kind() {
	case "macro_definition", "macro_invocation":
		c.limit(NamingConvention, "rust_style_macro_unproved")
	case "integer_literal", "float_literal":
		if scope.executable && !scope.constants && !scope.test {
			c.limit(MagicNumber, "rust_style_macro_unproved")
		}
	case "line_comment", "block_comment":
		c.comment(node, true)
		c.limit(CommentedOutCode, "rust_style_macro_unproved")
		return
	}
	for child := range node.NamedChildren() {
		c.macro(child, scope)
	}
}

func (c *rustStyleCollector) limit(id RuleID, reason string) {
	if c.evidence.reasons == nil {
		c.evidence.reasons = map[RuleID]string{}
	}
	if c.evidence.reasons[id] == "" {
		c.evidence.reasons[id] = reason
	}
}
