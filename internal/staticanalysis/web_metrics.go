package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

func parseWebMetrics(ctx context.Context, source *review.SourceSnapshot, grammar *transit.Language, typed, commonJS bool, runtime jsxRuntime) (sourceMetrics, error) {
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
	var style styleEvidence
	types := webTypeCollector{ctx: ctx, source: input, typed: typed, aliases: make(map[string]string)}
	branchShapeBudget := maxTreeNodes
	duplicates := webDuplicateCollector{source: input, commonJS: commonJS}
	if len(tokens) <= maxDuplicateTokensPerFile {
		duplicates.shapeBudget = maxTreeNodes
		duplicates.boundaryEnds = make(map[int]bool)
	}
	path := strings.ToLower(source.Path)
	ambient := strings.HasSuffix(path, ".d.ts") || strings.HasSuffix(path, ".d.mts") || strings.HasSuffix(path, ".d.cts")
	scope := webScope{style: webStyleScope{ambient: ambient}}
	if !collectWebFunctions(ctx, input, root, transit.Node{}, scope, &sites, &branchShapeBudget, &types, &duplicates, &style) {
		return sourceMetrics{reason: "syntax_incomplete"}, ctx.Err()
	}
	if !ambient && len(tokens) != 0 && root.EndByte() > root.StartByte() {
		sites = append(sites, webBranchRegion(ctx, input, root, "", "", "program", "", &branchShapeBudget))
	}
	callbacks := make(map[int]string)
	semantic := collectWebSemanticEvidence(ctx, input, root, &duplicates, &style, callbacks, runtime)
	if duplicates.jestProxyGlobals && styleTestPath(source.Path) {
		proxies := webProxyMocks(ctx, root, input, tokens)
		for i := range sites {
			if proxy, ok := proxies[sites[i].start]; ok {
				sites[i].duplicateProxy = &proxy
			}
		}
	}
	for i := range sites {
		sites[i].callbackSite = callbacks[sites[i].start]
		if evidence := semantic[sites[i].start]; evidence != nil {
			sites[i].semantic = *evidence
		}
	}
	result, err := finishTreeMetrics(ctx, source.Content, "", sites, tokens)
	if err != nil || !result.complete {
		return result, err
	}
	if err := finishTypeParts(ctx, source.Content, types.parts); err != nil {
		return sourceMetrics{}, err
	}
	result.types, result.typeAliases = types.parts, types.aliases
	result.webModule = types.module
	for declaration := range root.NamedChildren() {
		if err := ctx.Err(); err != nil {
			return sourceMetrics{}, err
		}
		if webNonExecutableDeclaration(declaration) {
			result.duplicateBlockExcluded = append(result.duplicateBlockExcluded, webBranchSpan(declaration))
		}
	}
	result.style = style
	if err := duplicates.finish(ctx, source.Content, &result); err != nil {
		return sourceMetrics{}, err
	}
	if file := semantic[webFileEvidence]; file != nil {
		result.semanticIssues, result.semanticReasons, err = finishSemanticEvidence(ctx, source.Content, *file)
		if err != nil {
			return sourceMetrics{}, err
		}
	}
	return result, nil
}

func webTrivia(kind string) bool {
	return kind == "comment" || kind == "hash_bang_line"
}

func webNonExecutableDeclaration(node transit.Node) bool {
	switch node.Kind() {
	case "import_statement", "interface_declaration", "type_alias_declaration", "ambient_declaration":
		return true
	case "export_statement":
		if _, reexport := node.ChildByFieldName("source"); reexport {
			return true
		}
		if declaration, declared := node.ChildByFieldName("declaration"); declared {
			switch declaration.Kind() {
			case "interface_declaration", "type_alias_declaration", "ambient_declaration":
				return true
			}
		}
	}
	return false
}

type webScope struct {
	owner, function string
	types           webTypePath
	style           webStyleScope
}

func collectWebFunctions(ctx context.Context, input []byte, node, parent transit.Node, scope webScope, sites *[]treeMetricSite, branchShapeBudget *int, types *webTypeCollector, duplicates *webDuplicateCollector, style *styleEvidence) bool {
	if ctx.Err() != nil {
		return false
	}
	scope.types = types.enter(node, parent, scope.types)
	scope.style = scope.style.enter(input, style, node, parent)
	duplicates.note(node, parent)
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
	if !scope.style.ambient {
		if name, ok := webComputedBranchName(node); ok {
			*sites = append(*sites, webBranchRegion(ctx, input, name, scope.owner, "", name.Kind(), scope.function, branchShapeBudget))
		}
		if body, ok := webClassBranchBody(node); ok {
			name := webDeclaredName(input, node, parent)
			if name == "" {
				if property, ok := node.ChildByFieldName("property"); ok {
					name = property.Text(input)
				}
			}
			*sites = append(*sites, webBranchRegion(ctx, input, body, scope.owner, name, node.Kind(), scope.function, branchShapeBudget))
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
		boolean, unknown, dynamic, booleanReferences := types.booleanParameters(node, scope.types)
		flow := measureWebFlow(ctx, input, node, body, branchShapeBudget)
		values := map[RuleID]int{MaxParameters: parameters, MaxBooleanParameters: boolean, MaxCyclomaticComplexity: flow.complexity,
			MaxNestingDepth: flow.nesting, MaxBooleanOperators: flow.booleanOperators}
		flow.structure.addValues(values)
		*sites = append(*sites, treeMetricSite{
			functionMetrics: functionMetrics{
				owner: scope.owner, name: name, signature: signature, parent: scope.function, closure: anonymous,
				values: values, booleanUnknown: unknown, booleanDynamic: dynamic, booleanReferences: booleanReferences,
			},
			start: node.StartByte(), end: node.EndByte(), bodyStart: body.StartByte(), bodyEnd: body.EndByte(),
			branches: flow.branches, duplicateShape: webBranchShape(ctx, &duplicates.shapeBudget, body),
			callChain: flow.structure.chainSpan,
		})
		scope.function = webQualifiedName(scope.function, name)
	}
	for child := range node.NamedChildren() {
		if !collectWebFunctions(ctx, input, child, node, scope, sites, branchShapeBudget, types, duplicates, style) {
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
	logicalGroups                         int
	structure                             functionStructure
	branches                              branchEvidence
	branchShapeBudget                     *int
	region                                bool
}

type webFlowPath struct {
	parent                                                  string
	nesting, cognitiveDepth, loopDepth, chain, logicalGroup int
	expression                                              *int
	functionBindings                                        map[string]struct{}
	branch                                                  webBranchPath
	skipBranches                                            bool
	chainSpan                                               branchSpan
}

func (p *webFlowPath) enterControl(flow *webFlow) {
	flow.structure.cognitive.control(p.cognitiveDepth)
	p.nesting++
	p.cognitiveDepth++
}

func measureWebFlow(ctx context.Context, input []byte, function, body transit.Node, branchShapeBudget *int) webFlow {
	flow := webFlow{complexity: 1, branchShapeBudget: branchShapeBudget}
	path := webFlowPath{functionBindings: make(map[string]struct{}), branch: webBranchPath{scope: &webBranchScope{}}}
	remember := func(name string) {
		path.functionBindings[name] = struct{}{}
		path.branch.scope.remember(name)
	}
	if parameters, ok := function.ChildByFieldName("parameters"); ok {
		for parameter := range parameters.NamedChildren() {
			webBoundNames(ctx, input, parameter, remember)
		}
		measureWebBranch(ctx, input, parameters, path, &flow)
	} else if parameter, ok := function.ChildByFieldName("parameter"); ok {
		webBoundNames(ctx, input, parameter, remember)
	}
	if body.Kind() == "statement_block" {
		for child := range body.NamedChildren() {
			switch child.Kind() {
			case "function_declaration", "generator_function_declaration":
				if name, ok := child.ChildByFieldName("name"); ok {
					webBoundNames(ctx, input, name, func(name string) { path.functionBindings[name] = struct{}{} })
				}
			}
		}
	}
	measureWebBranch(ctx, input, body, path, &flow)
	return flow
}

func measureWebBranch(ctx context.Context, input []byte, node transit.Node, path webFlowPath, flow *webFlow) {
	kind := node.Kind()
	if ctx.Err() != nil || webFunction(kind) {
		return
	}
	if kind == "computed_property_name" && (path.parent == "field_definition" || path.parent == "public_field_definition") {
		if flow.region {
			return
		}
		path.skipBranches = true
	}
	if _, ok := webClassBranchBody(node); ok {
		if flow.region {
			return
		}
		path.skipBranches = true
	}
	var operators int
	if path.expression == nil {
		path.expression = &operators
	}
	if path.logicalGroup == 0 {
		flow.logicalGroups++
		path.logicalGroup = flow.logicalGroups
	}
	var deferredInitializer transit.Node
	var tryBody branchSpan
	var splitLogicalOperands bool
	switch kind {
	case "if_statement":
		flow.complexity++
		if path.parent == "else_clause" {
			flow.structure.cognitive.continuation()
		} else {
			if !path.skipBranches {
				path.branch.recordIf(ctx, input, node, flow)
			}
			path.enterControl(flow)
		}
	case "else_clause":
		if !webHasDirectChild(node, "if_statement") {
			flow.structure.cognitive.continuation()
		}
	case "for_statement", "for_in_statement", "while_statement", "do_statement":
		flow.complexity++
		path.enterControl(flow)
		path.loopDepth++
		flow.structure.nestedLoops = max(flow.structure.nestedLoops, path.loopDepth)
	case "try_statement":
		if body, ok := node.ChildByFieldName("body"); ok {
			tryBody = webBranchSpan(body)
		}
	case "catch_clause":
		if !path.skipBranches {
			webRecordCatch(ctx, node, path.branch.tryBody, &flow.branches)
		}
		flow.complexity++
		path.enterControl(flow)
	case "ternary_expression":
		if !path.skipBranches {
			path.branch.recordTernary(node, input, &flow.branches)
		}
		flow.complexity++
		path.enterControl(flow)
	case "switch_statement":
		if !path.skipBranches {
			webRecordSwitch(ctx, node, flow)
		}
		path.enterControl(flow)
		flow.structure.switchCases = max(flow.structure.switchCases, webSwitchCases(ctx, node))
	case "switch_case":
		flow.complexity++
	case "statement_block":
		path.branch.scope = &webBranchScope{outer: path.branch.scope}
	case "with_statement":
		path.branch.dynamic = true
	case "binary_expression", "augmented_assignment_expression":
		splitLogicalOperands = kind == "binary_expression"
		if operator, ok := node.ChildByFieldName("operator"); ok {
			switch operator.Kind() {
			case "&&", "||":
				splitLogicalOperands = false
				flow.complexity++
				(*path.expression)++
				flow.booleanOperators = max(flow.booleanOperators, *path.expression)
				flow.structure.cognitive.logical(path.logicalGroup, operator.StartByte(), operator.Kind())
			case "??", "&&=", "||=", "??=":
				flow.complexity++
			}
		}
	case "call_expression", "member_expression", "subscript_expression":
		// TypeScript calls store the optional marker as an unnamed token.
		if webHasDirectChild(node, "optional_chain") || webHasDirectChild(node, "?.") {
			flow.complexity++
		}
	case "class_static_block":
		// A class initializer has its own var bindings, even when the class is local.
		path.functionBindings = make(map[string]struct{})
		path.branch.ternary = transit.Node{}
	case "field_definition", "public_field_definition":
		if !webHasDirectChild(node, "static") {
			// An instance initializer executes at construction, after the class definition is evaluated.
			deferredInitializer, _ = node.ChildByFieldName("value")
		}
	}
	flow.nesting = max(flow.nesting, path.nesting)
	flow.structure.localVariables += webLocalBindings(ctx, input, node, path.parent, path.functionBindings)
	if kind == "call_expression" || kind == "new_expression" {
		if path.chain == 0 {
			path.chainSpan = webBranchSpan(node)
		}
		path.chain++
		flow.structure.recordChain(path.chain, path.chainSpan)
	}
	var receiver, alternativeReceiver transit.Node
	if path.chain > 0 {
		receiver, alternativeReceiver = webChainReceivers(node)
	}
	for child := range node.NamedChildren() {
		if deferredInitializer != (transit.Node{}) && deferredInitializer.Equal(child) {
			continue
		}
		childPath := path
		childPath.parent = kind
		childPath.branch.tryBody = tryBody
		if webSeparateExpressions(node, child, kind) {
			childPath.expression = nil
			childPath.logicalGroup = 0
		} else if splitLogicalOperands {
			childPath.logicalGroup = 0
		}
		if !receiver.Equal(child) && !alternativeReceiver.Equal(child) {
			childPath.chain = 0
		}
		measureWebBranch(ctx, input, child, childPath, flow)
		if kind == "statement_block" || kind == "program" {
			path.branch.scope.rememberDeclaration(ctx, input, child)
		}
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
