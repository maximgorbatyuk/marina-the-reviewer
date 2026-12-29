package staticanalysis

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
	"github.com/xo/transit/grammars/rust"
)

func parseRustMetrics(ctx context.Context, source *review.SourceSnapshot, _ string) (sourceMetrics, error) {
	if err := ctx.Err(); err != nil {
		return sourceMetrics{}, err
	}
	if source == nil || len(source.Content) > maxTreeSourceBytes {
		return sourceMetrics{reason: "structural_source_limit"}, nil
	}
	tree, reason, err := parseTransitTree(ctx, rust.Language(), []byte(source.Content))
	if tree == nil {
		return sourceMetrics{reason: reason}, err
	}
	defer tree.Close()
	root := tree.RootNode()
	tokens, err := transitMetricTokens(ctx, root, rustComment)
	if err != nil || tokens == nil {
		return sourceMetrics{reason: "structural_budget_limit"}, err
	}
	var sites rustMetricSites
	collectRustSites(ctx, source.Content, root, transit.Node{}, rustMetricScope{}, &sites)
	if err := ctx.Err(); err != nil {
		return sourceMetrics{}, err
	}
	if len(sites.docAttributes) != 0 {
		kept := tokens[:0]
		attributes := sites.docAttributes
		for _, token := range tokens {
			if err := ctx.Err(); err != nil {
				return sourceMetrics{}, err
			}
			for len(attributes) > 0 && attributes[0].end <= token.start {
				attributes = attributes[1:]
			}
			if len(attributes) == 0 || token.start < attributes[0].start || token.end > attributes[0].end {
				kept = append(kept, token)
			}
		}
		tokens = kept
	}
	return finishTreeMetrics(ctx, source.Content, "", sites.functions, tokens)
}

type rustMetricScope struct {
	owner, function string
}

type rustMetricSites struct {
	functions     []treeMetricSite
	docAttributes []metricToken
}

func rustComment(kind string) bool {
	return kind == "line_comment" || kind == "block_comment" || kind == "shebang"
}

func rustMacro(kind string) bool {
	// Macro arguments can use grammar unrelated to a Rust expression.
	return kind == "macro_definition" || kind == "macro_invocation" || kind == "token_tree" || kind == "token_tree_pattern"
}

func rustCallable(kind string) bool {
	// An async block's branches run when the future is polled.
	return kind == "function_item" || kind == "closure_expression" || kind == "async_block"
}

func collectRustSites(ctx context.Context, source string, node, parent transit.Node, scope rustMetricScope, sites *rustMetricSites) {
	kind := node.Kind()
	if ctx.Err() != nil || rustComment(kind) || rustMacro(kind) {
		return
	}
	switch kind {
	case "attribute_item", "inner_attribute_item":
		for attribute := range node.NamedChildren() {
			if rustDocAttribute(source, attribute) {
				sites.docAttributes = append(sites.docAttributes, metricToken{start: node.StartByte(), end: node.EndByte()})
				return
			}
		}
	case "mod_item", "trait_item":
		if name, ok := node.ChildByFieldName("name"); ok {
			scope.owner = rustQualifiedName(scope.owner, rustNodeText(source, name))
		}
	case "impl_item":
		if typ, ok := node.ChildByFieldName("type"); ok {
			owner := rustTypeText(ctx, source, typ)
			if trait, exists := node.ChildByFieldName("trait"); exists {
				owner = "<" + owner + " as " + rustTypeText(ctx, source, trait) + ">"
			}
			scope.owner = rustQualifiedName(scope.owner, owner)
		}
	case "function_item", "closure_expression", "async_block":
		if site, ok := rustFunctionSite(ctx, source, node, parent, scope); ok {
			sites.functions = append(sites.functions, site)
			scope.function = rustQualifiedName(scope.function, site.name)
		}
	}
	for child := range node.NamedChildren() {
		collectRustSites(ctx, source, child, node, scope, sites)
		if ctx.Err() != nil {
			return
		}
	}
}

func rustDocAttribute(source string, attribute transit.Node) bool {
	if attribute.Kind() != "attribute" {
		return false
	}
	value, ok := attribute.ChildByFieldName("value")
	if !ok {
		return false
	}
	for name := range attribute.NamedChildren() {
		if rustComment(name.Kind()) {
			continue
		}
		if name.Kind() != "identifier" || rustNodeText(source, name) != "doc" {
			return false
		}
		break
	}
	// Byte and C strings can share the text-string node kinds.
	switch value.Kind() {
	case "string_literal":
		return strings.HasPrefix(rustNodeText(source, value), `"`)
	case "raw_string_literal":
		return strings.HasPrefix(rustNodeText(source, value), "r")
	default:
		return false
	}
}

func rustQualifiedName(outer, name string) string {
	if outer == "" {
		return name
	}
	return outer + "::" + name
}

func rustFunctionSite(ctx context.Context, source string, node, parent transit.Node, scope rustMetricScope) (treeMetricSite, bool) {
	kind := node.Kind()
	body, ok := node.ChildByFieldName("body")
	if kind == "async_block" {
		for child := range node.NamedChildren() {
			if child.Kind() == "block" {
				body, ok = child, true
				break
			}
		}
	}
	if !ok {
		return treeMetricSite{}, false
	}
	name := "closure"
	if kind == "async_block" {
		name = "async block"
	}
	if declared, exists := node.ChildByFieldName("name"); exists {
		name = rustNodeText(source, declared)
	} else if parent.Kind() == "let_declaration" {
		binding, hasBinding := parent.ChildByFieldName("pattern")
		if hasBinding && binding.Kind() == "identifier" {
			name = rustNodeText(source, binding)
		}
	}
	count, signature := rustSignature(ctx, source, node)
	flow := measureRustFlow(ctx, body)
	return treeMetricSite{
		functionMetrics: functionMetrics{
			owner: scope.owner, name: name, signature: signature, parent: scope.function, closure: kind != "function_item",
			values: map[RuleID]int{
				MaxParameters: count, MaxCyclomaticComplexity: flow.complexity,
				MaxNestingDepth: flow.nesting, MaxBooleanOperators: flow.booleans,
			},
		},
		start: node.StartByte(), end: node.EndByte(), bodyStart: body.StartByte(), bodyEnd: body.EndByte(),
	}, true
}

func rustSignature(ctx context.Context, source string, node transit.Node) (int, string) {
	var signature strings.Builder
	count := 0
	if parameters, ok := node.ChildByFieldName("parameters"); ok {
		for parameter := range parameters.NamedChildren() {
			if ctx.Err() != nil {
				return 0, ""
			}
			kind := parameter.Kind()
			if rustComment(kind) || kind == "attribute_item" {
				continue
			}
			pattern, hasPattern := parameter.ChildByFieldName("pattern")
			typedReceiver := hasPattern && pattern.Kind() == "self"
			if kind != "self_parameter" && !typedReceiver {
				count++
			}
			typ, hasType := parameter.ChildByFieldName("type")
			switch {
			case hasType:
				if typedReceiver {
					signature.WriteString("self:")
				}
				signature.WriteString(rustTypeText(ctx, source, typ))
			case kind == "self_parameter":
				signature.WriteString(rustTypeText(ctx, source, parameter))
			case kind == "variadic_parameter":
				signature.WriteString("...")
			default:
				signature.WriteByte('?')
			}
			signature.WriteByte(0)
		}
	}
	for _, field := range []string{"type_parameters", "return_type"} {
		if child, ok := node.ChildByFieldName(field); ok {
			signature.WriteString(rustTypeText(ctx, source, child))
		}
		signature.WriteByte(0)
	}
	return count, review.Hash(signature.String())
}

func rustNodeText(source string, node transit.Node) string {
	return source[node.StartByte():node.EndByte()]
}

func rustTypeText(ctx context.Context, source string, node transit.Node) string {
	var spelling strings.Builder
	lastWord := false
	var visit func(transit.Node)
	visit = func(part transit.Node) {
		if rustComment(part.Kind()) || ctx.Err() != nil {
			return
		}
		if part.ChildCount() != 0 {
			for child := range part.Children() {
				visit(child)
			}
			return
		}
		text := rustNodeText(source, part)
		first, _ := utf8.DecodeRuneInString(text)
		if lastWord && rustWordRune(first) {
			spelling.WriteByte(' ')
		}
		spelling.WriteString(text)
		last, _ := utf8.DecodeLastRuneInString(text)
		lastWord = rustWordRune(last)
	}
	visit(node)
	return spelling.String()
}

func rustWordRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r)
}

type rustFlow struct {
	complexity, nesting, booleans int
}

func measureRustFlow(ctx context.Context, body transit.Node) rustFlow {
	flow := rustFlow{complexity: 1}
	var visit func(node transit.Node, parentKind string, depth int, expression *int)
	visit = func(node transit.Node, parentKind string, depth int, expression *int) {
		if ctx.Err() != nil {
			return
		}
		kind := node.Kind()
		if rustCallable(kind) || rustMacro(kind) || rustComment(kind) {
			return
		}
		var localOperators int
		if strings.HasSuffix(kind, "_expression") || kind == "let_chain" {
			if expression == nil {
				expression = &localOperators
			}
		} else {
			expression = nil
		}
		switch kind {
		case "if_expression":
			flow.complexity++
			if parentKind != "else_clause" {
				depth++
			}
			expression = nil
		case "loop_expression", "while_expression", "for_expression":
			flow.complexity++
			depth++
			expression = nil
		case "match_expression":
			depth++
			expression = nil
		case "match_pattern":
			flow.complexity += rustMatchDecisions(node)
		case "try_expression":
			flow.complexity++
		case "binary_expression":
			if operator, ok := node.ChildByFieldName("operator"); ok && rustBooleanOperator(operator.Kind()) {
				(*expression)++
				flow.complexity++
			}
		case "let_chain":
			for child := range node.Children() {
				if rustBooleanOperator(child.Kind()) {
					(*expression)++
					flow.complexity++
				}
			}
		case "array_expression", "tuple_expression":
			expression = nil
		case "const_item", "static_item", "const_block", "mod_item", "impl_item", "trait_item":
			return
		}
		if expression != nil {
			flow.booleans = max(flow.booleans, *expression)
		}
		flow.nesting = max(flow.nesting, depth)
		var alternative transit.Node
		if kind == "let_declaration" {
			if alt, ok := node.ChildByFieldName("alternative"); ok {
				alternative = alt
				flow.complexity++
			}
		}
		index := false
		for child := range node.NamedChildren() {
			if rustComment(child.Kind()) {
				continue
			}
			innerDepth, innerExpression := depth, expression
			if child.Equal(alternative) {
				innerDepth++
			}
			if kind == "index_expression" && index {
				innerExpression = nil
			}
			index = true
			visit(child, kind, innerDepth, innerExpression)
		}
	}
	visit(body, "", 0, nil)
	return flow
}

func rustBooleanOperator(kind string) bool {
	return kind == "&&" || kind == "||"
}

func rustMatchDecisions(pattern transit.Node) int {
	decisions := 1
	for child := range pattern.Children() {
		if rustComment(child.Kind()) {
			continue
		}
		if rustIrrefutablePattern(child) {
			decisions = 0
		}
		break
	}
	if _, guarded := pattern.ChildByFieldName("condition"); guarded {
		decisions++
	}
	return decisions
}

func rustIrrefutablePattern(pattern transit.Node) bool {
	switch pattern.Kind() {
	case "_":
		return true
	case "ref_pattern", "mut_pattern":
		// Bare identifiers can resolve to constants. Explicit binding modifiers disambiguate them.
		for child := range pattern.NamedChildren() {
			if child.Kind() != "mutable_specifier" && !rustComment(child.Kind()) {
				return child.Kind() == "identifier" || rustIrrefutablePattern(child)
			}
		}
	case "captured_pattern":
		pastBinding := false
		for child := range pattern.Children() {
			if rustComment(child.Kind()) {
				continue
			}
			if pastBinding {
				return rustIrrefutablePattern(child)
			}
			pastBinding = child.Kind() == "@"
		}
	case "tuple_pattern":
		// The grammar also uses tuple_pattern for a grouped pattern without a comma.
		seen := false
		for child := range pattern.Children() {
			kind := child.Kind()
			if kind == "(" || kind == ")" || rustComment(kind) {
				continue
			}
			if seen || !rustIrrefutablePattern(child) {
				return false
			}
			seen = true
		}
		return seen
	}
	return false
}
