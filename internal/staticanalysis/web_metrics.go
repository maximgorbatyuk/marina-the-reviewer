package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

func parseWebMetrics(ctx context.Context, source *review.SourceSnapshot, grammar *transit.Language) (sourceMetrics, error) {
	if source == nil {
		return sourceMetrics{}, ctx.Err()
	}
	if len(source.Content) > maxTreeSourceBytes {
		return sourceMetrics{reason: "structural_source_limit"}, ctx.Err()
	}
	input := []byte(source.Content)
	tree, reason, err := parseTransitTree(ctx, grammar, input)
	if tree == nil || err != nil {
		return sourceMetrics{reason: reason}, err
	}
	defer tree.Close()
	root := tree.RootNode()
	tokens, err := transitMetricTokens(ctx, root, webTrivia)
	if err != nil || tokens == nil {
		return sourceMetrics{reason: "structural_budget_limit"}, err
	}
	var sites []treeMetricSite
	if !collectWebFunctions(ctx, input, root, transit.Node{}, webScope{}, &sites) {
		return sourceMetrics{reason: "syntax_incomplete"}, ctx.Err()
	}
	return finishTreeMetrics(ctx, source.Content, "", sites, tokens)
}

func webTrivia(kind string) bool {
	return kind == "comment" || kind == "hash_bang_line"
}

type webScope struct {
	owner, function string
}

func collectWebFunctions(ctx context.Context, input []byte, node, parent transit.Node, scope webScope, sites *[]treeMetricSite) bool {
	if ctx.Err() != nil {
		return false
	}
	switch node.Kind() {
	case "class", "class_declaration", "abstract_class_declaration", "internal_module", "module":
		name := webDeclaredName(input, node, parent)
		if name == "" {
			name = node.Kind()
		}
		scope.owner = webQualifiedName(scope.owner, name)
	case "object":
		if name := webBindingName(input, node, parent); name != "" {
			scope.owner = webQualifiedName(scope.owner, name)
		}
	}
	if webFunction(node.Kind()) {
		body, ok := node.ChildByFieldName("body")
		if !ok {
			return false
		}
		name := webDeclaredName(input, node, parent)
		anonymous := name == ""
		if anonymous {
			name = strings.ReplaceAll(node.Kind(), "_", " ")
		}
		parameters, signature := webFunctionParameters(ctx, input, node, parent)
		flow := measureWebFlow(ctx, node, body)
		*sites = append(*sites, treeMetricSite{
			functionMetrics: functionMetrics{
				owner: scope.owner, name: name, signature: signature, parent: scope.function, closure: anonymous,
				values: map[RuleID]int{MaxParameters: parameters, MaxCyclomaticComplexity: flow.complexity,
					MaxNestingDepth: flow.nesting, MaxBooleanOperators: flow.booleanOperators},
			},
			start: node.StartByte(), end: node.EndByte(), bodyStart: body.StartByte(), bodyEnd: body.EndByte(),
		})
		scope.function = webQualifiedName(scope.function, name)
	}
	for child := range node.NamedChildren() {
		if !collectWebFunctions(ctx, input, child, node, scope, sites) {
			return false
		}
	}
	return ctx.Err() == nil
}

func webFunction(kind string) bool {
	switch kind {
	case "function_declaration", "function_expression", "generator_function", "generator_function_declaration", "arrow_function", "method_definition":
		return true
	}
	return false
}

func webDeclaredName(input []byte, node, parent transit.Node) string {
	if name := webBindingName(input, node, parent); name != "" {
		return name
	}
	if name, ok := node.ChildByFieldName("name"); ok {
		return webNameText(input, name)
	}
	return ""
}

func webBindingName(input []byte, node, parent transit.Node) string {
	if parent == (transit.Node{}) {
		return ""
	}
	var valueField, nameField string
	switch parent.Kind() {
	case "variable_declarator", "public_field_definition":
		valueField, nameField = "value", "name"
	case "field_definition":
		valueField, nameField = "value", "property"
	case "pair":
		valueField, nameField = "value", "key"
	case "assignment_expression":
		valueField, nameField = "right", "left"
	case "export_statement":
		if value, ok := parent.ChildByFieldName("value"); ok && value.Equal(node) {
			return "default"
		}
		return ""
	default:
		return ""
	}
	value, ok := parent.ChildByFieldName(valueField)
	if !ok || !value.Equal(node) {
		return ""
	}
	name, ok := parent.ChildByFieldName(nameField)
	if !ok {
		return ""
	}
	return webNameText(input, name)
}

func webNameText(input []byte, node transit.Node) string {
	const maximumNameBytes = 256
	if node.EndByte()-node.StartByte() <= maximumNameBytes {
		return node.Text(input)
	}
	return webHashedName(input[node.StartByte():node.EndByte()])
}

func webQualifiedName(parent, name string) string {
	if parent == "" {
		return name
	}
	qualified := parent + "." + name
	if len(qualified) <= 256 {
		return qualified
	}
	return webHashedName([]byte(parent)) + "." + name
}

func webHashedName(text []byte) string {
	digest := sha256.Sum256(text)
	return "#" + hex.EncodeToString(digest[:])
}

func webFunctionParameters(ctx context.Context, input []byte, node, parent transit.Node) (int, string) {
	digest := sha256.New()
	for _, kind := range []string{"get", "set", "static"} {
		if webHasDirectChild(node, kind) || kind == "static" && parent != (transit.Node{}) &&
			(parent.Kind() == "public_field_definition" || parent.Kind() == "field_definition") && webHasDirectChild(parent, kind) {
			writeMetricHashToken(digest, "method", kind)
		}
	}
	for _, field := range []string{"type_parameters", "return_type"} {
		if value, ok := node.ChildByFieldName(field); ok {
			writeMetricHashToken(digest, field, "")
			writeWebSyntax(ctx, input, value, func(kind, text string) { writeMetricHashToken(digest, kind, text) })
		}
	}
	count := 0
	if parameters, ok := node.ChildByFieldName("parameters"); ok {
		for parameter := range parameters.NamedChildren() {
			if ctx.Err() != nil {
				break
			}
			if webTrivia(parameter.Kind()) {
				continue
			}
			shape := parameter.Kind()
			if shape == "required_parameter" || shape == "optional_parameter" {
				if pattern, ok := parameter.ChildByFieldName("pattern"); ok {
					shape += ":" + pattern.Kind()
					if pattern.Kind() == "this" {
						continue
					}
				}
			}
			writeMetricHashToken(digest, "parameter", shape)
			if value, ok := parameter.ChildByFieldName("type"); ok {
				writeWebSyntax(ctx, input, value, func(kind, text string) { writeMetricHashToken(digest, kind, text) })
			}
			count++
		}
	} else if _, ok := node.ChildByFieldName("parameter"); ok {
		writeMetricHashToken(digest, "parameter", "identifier")
		count = 1
	}
	return count, hex.EncodeToString(digest.Sum(nil))
}

func writeWebSyntax(ctx context.Context, input []byte, node transit.Node, write func(string, string)) {
	if ctx.Err() != nil || webTrivia(node.Kind()) {
		return
	}
	if node.ChildCount() == 0 {
		write(node.Kind(), node.Text(input))
		return
	}
	for child := range node.Children() {
		writeWebSyntax(ctx, input, child, write)
	}
}

func webHasDirectChild(node transit.Node, kind string) bool {
	for child := range node.Children() {
		if child.Kind() == kind {
			return true
		}
	}
	return false
}

type webFlow struct {
	complexity, nesting, booleanOperators int
}

func measureWebFlow(ctx context.Context, function, body transit.Node) webFlow {
	flow := webFlow{complexity: 1}
	if parameters, ok := function.ChildByFieldName("parameters"); ok {
		measureWebBranch(ctx, parameters, "", 0, nil, &flow)
	}
	measureWebBranch(ctx, body, "", 0, nil, &flow)
	return flow
}

func measureWebBranch(ctx context.Context, node transit.Node, parent string, depth int, expression *int, flow *webFlow) {
	kind := node.Kind()
	if ctx.Err() != nil || webFunction(kind) {
		return
	}
	var operators int
	if expression == nil {
		expression = &operators
	}
	switch kind {
	case "if_statement":
		flow.complexity++
		if parent != "else_clause" {
			depth++
		}
	case "for_statement", "for_in_statement", "while_statement", "do_statement", "catch_clause", "ternary_expression":
		flow.complexity++
		depth++
	case "switch_statement":
		depth++
	case "switch_case":
		flow.complexity++
	case "binary_expression", "augmented_assignment_expression":
		if operator, ok := node.ChildByFieldName("operator"); ok {
			switch operator.Kind() {
			case "&&", "||":
				flow.complexity++
				(*expression)++
				flow.booleanOperators = max(flow.booleanOperators, *expression)
			case "??", "&&=", "||=", "??=":
				flow.complexity++
			}
		}
	case "call_expression", "member_expression", "subscript_expression":
		// TypeScript calls store the optional marker as an unnamed token.
		if webHasDirectChild(node, "optional_chain") || webHasDirectChild(node, "?.") {
			flow.complexity++
		}
	}
	flow.nesting = max(flow.nesting, depth)
	var deferredInitializer transit.Node
	if (kind == "field_definition" || kind == "public_field_definition") && !webHasDirectChild(node, "static") {
		// An instance initializer executes at construction, after the class definition is evaluated.
		deferredInitializer, _ = node.ChildByFieldName("value")
	}
	for child := range node.NamedChildren() {
		if deferredInitializer != (transit.Node{}) && deferredInitializer.Equal(child) {
			continue
		}
		childExpression := expression
		if webSeparateExpressions(node, child, kind) {
			childExpression = nil
		}
		measureWebBranch(ctx, child, kind, depth, childExpression, flow)
	}
}

func webSeparateExpressions(node, child transit.Node, kind string) bool {
	switch kind {
	case "arguments", "array", "array_pattern", "object", "object_pattern", "pair", "sequence_expression", "computed_property_name",
		"jsx_element", "jsx_self_closing_element", "jsx_expression", "jsx_attribute", "template_string", "template_substitution",
		"assignment_expression", "augmented_assignment_expression", "assignment_pattern", "object_assignment_pattern", "formal_parameters",
		"required_parameter", "optional_parameter", "ternary_expression", "statement_block", "switch_case", "switch_default", "field_definition", "public_field_definition",
		"lexical_declaration", "variable_declaration", "variable_declarator":
		return true
	case "subscript_expression":
		index, ok := node.ChildByFieldName("index")
		return ok && index.Equal(child)
	}
	return strings.HasSuffix(kind, "_statement")
}
