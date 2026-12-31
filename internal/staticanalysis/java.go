package staticanalysis

import (
	"context"
	"strconv"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
	javagrammar "github.com/xo/transit/grammars/java"
)

func parseJavaMetrics(ctx context.Context, source *review.SourceSnapshot, _ string) (sourceMetrics, error) {
	if err := ctx.Err(); err != nil {
		return sourceMetrics{}, err
	}
	if source == nil || len(source.Content) > maxTreeSourceBytes {
		return sourceMetrics{reason: "structural_source_limit"}, nil
	}
	input, ok := translateJavaSource(ctx, source.Content)
	if !ok {
		return sourceMetrics{reason: "java_unicode_incomplete"}, ctx.Err()
	}
	tree, reason, err := parseTransitTree(ctx, javagrammar.Language(), input.data)
	if tree == nil {
		return sourceMetrics{reason: reason}, err
	}
	defer tree.Close()
	root := tree.RootNode()
	tokens, err := transitMetricTokens(ctx, root, javaComment)
	if err != nil {
		return sourceMetrics{}, err
	}
	if tokens == nil {
		return sourceMetrics{reason: "structural_budget_limit"}, nil
	}
	for i := range tokens {
		if err := ctx.Err(); err != nil {
			return sourceMetrics{}, err
		}
		token := &tokens[i]
		translated := input.data[token.start:token.end]
		token.start, token.end = input.originalOffset(token.start), input.originalOffset(token.end)
		if token.start > token.end || token.end > len(source.Content) {
			return sourceMetrics{reason: "invalid_syntax_range"}, nil
		}
		if string(translated) != source.Content[token.start:token.end] {
			token.spelling = string(translated)
		}
	}
	var styles styleEvidence
	var literalCatalog javaLiteralCatalog
	var initializers []branchSpan
	sites, literals, literalReason, ok := javaMetricSites(ctx, root, input, &styles, &literalCatalog, &initializers)
	if !ok {
		return sourceMetrics{reason: "structural_budget_limit"}, ctx.Err()
	}
	packageName := javaPackageName(ctx, root, input.data)
	semantic := collectManagedSemantic(ctx, root, input.data, Java, javaSemanticSyntax, sites, input.originalOffset, false)
	result, err := finishTreeMetrics(ctx, source.Content, packageName, sites, tokens)
	if err != nil || !result.complete {
		return result, err
	}
	result.semanticIssues, result.semanticReasons, err = finishSemanticEvidence(ctx, source.Content, semantic)
	if err != nil {
		return sourceMetrics{}, err
	}
	result.types, result.typeAliases = javaTypeParts(ctx, root, input, packageName)
	result.javaInitializers = initializers
	result.duplicateLiterals, result.duplicateLiteralReason = literals, literalReason
	for key, span := range literalCatalog.methods {
		if span.valid() {
			literalCatalog.methods[key] = branchSpan{input.originalOffset(span.start), input.originalOffset(span.end)}
		}
	}
	result.javaLiteralCatalog = literalCatalog
	if len(literalCatalog.testOwners) != 0 {
		result.javaScenarios = javaScenarioEvidence(ctx, input, root)
	}
	result.style = styles
	return result, finishTypeParts(ctx, source.Content, result.types)
}

func javaPackageName(ctx context.Context, root transit.Node, input []byte) string {
	for node := range root.NamedChildren() {
		if ctx.Err() != nil {
			return ""
		}
		if node.Kind() == "package_declaration" {
			for child := range node.NamedChildren() {
				if child.Kind() == "identifier" || child.Kind() == "scoped_identifier" {
					return javaSignaturePart(ctx, child, input)
				}
			}
			break
		}
	}
	return ""
}

func javaComment(kind string) bool { return kind == "line_comment" || kind == "block_comment" }

type javaMetricScope struct {
	owner, enclosing string
	recordParameters transit.Node
	isRecord         bool
	templateLiteral  bool
	style            javaStyleScope
}

func javaMetricSites(ctx context.Context, root transit.Node, input javaLexicalInput, styles *styleEvidence, catalog *javaLiteralCatalog, initializers *[]branchSpan) ([]treeMetricSite, []duplicateLiteral, string, bool) {
	var sites []treeMetricSite
	var literals []duplicateLiteral
	var localCalls []javaLiteralLocalCall
	literalReason := ""
	mvc := javaMvcImports(ctx, root, input.data)
	mvcBudget := maxTreeNodes
	var walk func(transit.Node, string, javaMetricScope, int) bool
	walk = func(node transit.Node, parent string, scope javaMetricScope, depth int) bool {
		if ctx.Err() != nil || depth > maxTreeDepth {
			return false
		}
		kind := node.Kind()
		catalog.record(javaLiteralSyntax{ctx, input.data}, node, kind, scope.owner)
		scope.style = scope.style.enter(ctx, styles, input, node)
		if site, ok := javaBranchRegion(ctx, input, node, parent, scope); ok {
			sites = append(sites, site)
		}
		switch kind {
		case "method_invocation":
			syntax := javaLiteralSyntax{ctx, input.data}
			if invocation, ok := syntax.callNode(node); ok &&
				(invocation.receiver == (transit.Node{}) || invocation.receiver.Kind() == "this") && invocation.args.NamedChildCount() != 0 {
				localCalls = append(localCalls, javaLiteralLocalCall{owner: scope.owner, call: invocation})
			}
		case "block":
			if parent == "class_body" || parent == "enum_body_declarations" || parent == "static_initializer" {
				*initializers = append(*initializers, input.originalSpan(branchSpan{node.StartByte(), node.EndByte()}))
			}
		case "string_literal":
			if !scope.templateLiteral && literalReason != "duplicate_literal_limit" {
				start, end := node.StartByte(), node.EndByte()
				value, ok := javaStringLiteral(node.Text(input.data))
				switch {
				case !ok:
					literalReason = "java_string_literal_unverified"
				case value == "":
				case len(literals) == maxDuplicateLiteralsPerFile:
					literalReason = "duplicate_literal_limit"
				default:
					literals = append(literals, duplicateLiteral{
						span: branchSpan{start: input.originalOffset(start), end: input.originalOffset(end)}, value: value,
						java: collectJavaLiteralEvidence(ctx, input, node, scope.owner),
					})
				}
			}
		case "class_declaration", "interface_declaration", "record_declaration", "enum_declaration", "annotation_type_declaration", "enum_constant":
			if name, ok := node.ChildByFieldName("name"); ok {
				scope.owner = javaQualifiedName(scope.owner, name.Text(input.data))
			}
			catalog.recordFeignType(javaLiteralSyntax{ctx, input.data}, node, scope.owner)
			scope.recordParameters, scope.isRecord = node.ChildByFieldName("parameters")
		case "method_declaration", "constructor_declaration", "compact_constructor_declaration", "lambda_expression":
			body, hasBody := node.ChildByFieldName("body")
			if hasBody {
				name := "lambda"
				if declared, ok := node.ChildByFieldName("name"); ok {
					name = declared.Text(input.data)
				}
				parameters, ok := node.ChildByFieldName("parameters")
				if kind == "compact_constructor_declaration" {
					parameters, ok = scope.recordParameters, scope.isRecord
				}
				count, signature := 0, ""
				booleanCount, booleanUnknown := 0, 0
				if ok {
					count, signature = javaParameterSignature(ctx, parameters, input.data)
					booleanCount, booleanUnknown = javaBooleanParameters(parameters, input.data)
				}
				flow := measureJavaFlow(ctx, body, parameters, input.data)
				var target string
				var callbackSite string
				forwardArity := 0
				if kind == "lambda_expression" && booleanUnknown > 0 {
					target = javaLambdaTarget(ctx, node, input.data)
				}
				switch kind {
				case "lambda_expression":
					callbackSite = javaCallbackSite(ctx, node, input.data)
				case "method_declaration":
					forwardArity = javaForwardingArity(node, body, parameters, input.data)
				}
				mvcChains := mvc.prove(ctx, &mvcBudget, input, body, parameters, flow.mvcCandidates)
				sharedCalls := javaSharedCallPrefix(ctx, input, node, body, parameters)
				flow.branches.relocate(input.originalOffset)
				values := map[RuleID]int{
					MaxParameters: count, MaxBooleanParameters: booleanCount, MaxCyclomaticComplexity: flow.complexity, MaxNestingDepth: flow.nesting, MaxBooleanOperators: flow.booleans,
				}
				flow.structure.addValues(values)
				sites = append(sites, treeMetricSite{
					functionMetrics: functionMetrics{
						owner: scope.owner, name: name, signature: signature, parent: scope.enclosing, closure: kind == "lambda_expression",
						values: values, booleanUnknown: booleanUnknown,
						javaMvcChains:    mvcChains,
						javaSharedCalls:  sharedCalls,
						javaLambdaTarget: target,
						javaCallbackSite: callbackSite, javaForwardArity: forwardArity,
					},
					start: input.originalOffset(node.StartByte()), end: input.originalOffset(node.EndByte()),
					bodyStart: input.originalOffset(body.StartByte()), bodyEnd: input.originalOffset(body.EndByte()),
					branches:  flow.branches,
					callChain: input.originalSpan(flow.structure.chainSpan),
				})
				scope.enclosing = review.Hash(scope.enclosing + "\x00" + scope.owner + "\x00" + name + "\x00" + signature)
			}
		}
		for child := range node.NamedChildren() {
			childScope := scope
			childScope.templateLiteral = kind == "template_expression"
			if kind == "object_creation_expression" && child.Kind() == "class_body" {
				childScope.owner = javaQualifiedName(scope.owner, "anonymous")
				childScope.isRecord = false
				childScope.style.inheritedMethods = true
			}
			if kind == "enum_constant" && child.Kind() == "class_body" {
				childScope.style.inheritedMethods = true
				childScope.style.skipNumbers = false
			}
			if !walk(child, kind, childScope, depth+1) {
				return false
			}
		}
		return true
	}
	ok := walk(root, "", javaMetricScope{}, 0)
	if ok {
		catalog.recordReaderInputs(javaLiteralSyntax{ctx, input.data}, literals, localCalls)
	}
	return sites, literals, literalReason, ok
}

func javaQualifiedName(owner, name string) string {
	if owner == "" {
		return name
	}
	return owner + "." + name
}

func javaParameterSignature(ctx context.Context, parameters transit.Node, source []byte) (int, string) {
	if parameters == (transit.Node{}) {
		return 0, review.Hash("")
	}
	if parameters.Kind() == "identifier" {
		return 1, review.Hash("1:?")
	}
	var signature strings.Builder
	count := 0
	for parameter := range parameters.NamedChildren() {
		if ctx.Err() != nil {
			return 0, ""
		}
		var spelling string
		switch parameter.Kind() {
		case "identifier":
			spelling = "?"
		case "formal_parameter":
			if typ, ok := parameter.ChildByFieldName("type"); ok {
				spelling = javaSignaturePart(ctx, typ, source)
			}
			if dimensions, ok := parameter.ChildByFieldName("dimensions"); ok {
				spelling += javaSignaturePart(ctx, dimensions, source)
			}
		case "spread_parameter":
			for child := range parameter.NamedChildren() {
				if !javaSignatureIgnored(child.Kind()) && child.Kind() != "modifiers" && child.Kind() != "variable_declarator" {
					spelling = javaSignaturePart(ctx, child, source) + "[]"
					break
				}
			}
		default:
			continue
		}
		signature.WriteString(strconv.Itoa(len(spelling)))
		signature.WriteByte(':')
		signature.WriteString(spelling)
		count++
	}
	return count, review.Hash(signature.String())
}

func javaSignaturePart(ctx context.Context, node transit.Node, source []byte) string {
	var name strings.Builder
	var write func(transit.Node)
	write = func(node transit.Node) {
		if ctx.Err() != nil || javaSignatureIgnored(node.Kind()) {
			return
		}
		if node.ChildCount() == 0 {
			name.Write(source[node.StartByte():node.EndByte()])
			return
		}
		for child := range node.Children() {
			write(child)
			if ctx.Err() != nil {
				return
			}
		}
	}
	write(node)
	return name.String()
}

func javaSignatureIgnored(kind string) bool {
	return javaComment(kind) || kind == "annotation" || kind == "marker_annotation"
}

type javaFlow struct {
	complexity, nesting, booleans int
	structure                     functionStructure
	branches                      branchEvidence
	mvcCandidates                 []transit.Node
}

type javaFlowScope struct {
	nesting, cognitive, loops, logicalGroup       int
	sharedNesting, elseIf                         bool
	switchResult                                  *int
	switchStatement, switchValue, arrowResult     bool
	ternaryCondition, ternary, ternaryAlternative branchSpan
	ternaryNode                                   transit.Node
	tryBody                                       branchSpan
}

func measureJavaFlow(ctx context.Context, body, parameters transit.Node, source []byte) javaFlow {
	flow := javaFlow{complexity: 1}
	primitives := javaPrimitiveParameters(ctx, parameters, source)
	var visit func(transit.Node, javaFlowScope, *int) int
	visit = func(node transit.Node, scope javaFlowScope, expression *int) int {
		if ctx.Err() != nil {
			return 0
		}
		kind := node.Kind()
		if kind == "lambda_expression" || kind == "class_body" || kind == "enum_body" || kind == "interface_body" || kind == "annotation_type_body" {
			return 0
		}
		var operators int
		if javaExpression(kind) {
			if expression == nil {
				expression = &operators
			}
		} else {
			expression = nil
		}
		logicalOperator, isLogical := javaLogicalOperator(node)
		if isLogical && scope.logicalGroup < 0 {
			scope.logicalGroup = node.StartByte()
		} else if !isLogical && kind != "parenthesized_expression" {
			scope.logicalGroup = -1
		}
		switch kind {
		case "for_statement", "enhanced_for_statement", "while_statement", "do_statement":
			scope.loops++
			flow.structure.nestedLoops = max(flow.structure.nestedLoops, scope.loops)
			fallthrough
		case "if_statement", "ternary_expression", "catch_clause":
			flow.complexity++
			if !scope.sharedNesting {
				scope.nesting++
			}
			if scope.elseIf {
				flow.structure.cognitive.continuation()
			} else {
				flow.structure.cognitive.control(scope.cognitive)
				scope.cognitive++
			}
		case "switch_expression":
			scope.switchValue = !scope.switchStatement
			if scope.switchValue {
				scope.switchResult = new(int)
			}
			flow.structure.cognitive.control(scope.cognitive)
			scope.cognitive++
			fallthrough
		case "try_statement", "try_with_resources_statement", "synchronized_statement":
			scope.nesting++
		case "switch_block":
			flow.structure.switchCases = max(flow.structure.switchCases, javaSwitchBranches(ctx, node))
		case "switch_label":
			if first, ok := node.Child(0); ok && first.Kind() == "case" {
				flow.complexity++
			}
		case "guard":
			flow.complexity++
			flow.structure.cognitive.control(scope.cognitive)
		case "binary_expression":
			if isLogical {
				flow.complexity++
				*expression++
				flow.booleans = max(flow.booleans, *expression)
				flow.structure.cognitive.logical(scope.logicalGroup, logicalOperator.StartByte(), logicalOperator.Kind())
			}
		}
		collectJavaBranches(ctx, node, source, primitives, &scope, &flow.branches)
		flow.nesting = max(flow.nesting, scope.nesting)
		flow.structure.localVariables += javaLocalBindings(ctx, node, source)
		var alternative, index transit.Node
		var hasAlternative, hasIndex bool
		var tryBody branchSpan
		switch kind {
		case "if_statement":
			alternative, hasAlternative = node.ChildByFieldName("alternative")
			if hasAlternative && alternative.Kind() != "if_statement" {
				flow.structure.cognitive.continuation()
			}
		case "array_access":
			index, hasIndex = node.ChildByFieldName("index")
		case "try_statement", "try_with_resources_statement":
			if body, ok := node.ChildByFieldName("body"); ok {
				tryBody = javaBranchSpan(body)
			}
		}
		receiver, alternateReceiver := javaChainReceivers(node)
		chain := 0
		var locals []string
		statements := kind == "block" || kind == "constructor_body"
		if statements {
			defer func() {
				for _, name := range locals {
					delete(primitives, name)
				}
			}()
		}
		for child := range node.NamedChildren() {
			if ctx.Err() != nil {
				return 0
			}
			childExpression := expression
			if kind == "ternary_expression" || kind == "switch_expression" || hasIndex && child.Equal(index) {
				childExpression = nil
			}
			childScope := scope
			childScope.tryBody = tryBody
			inAlternative := hasAlternative && child.Equal(alternative)
			childScope.sharedNesting = inAlternative ||
				(kind == "try_statement" || kind == "try_with_resources_statement") && child.Kind() == "catch_clause"
			childScope.elseIf = inAlternative && child.Kind() == "if_statement"
			childScope.switchStatement = child.Kind() == "switch_expression" && javaSwitchStatement(node, child)
			childScope.arrowResult = scope.switchValue && kind == "switch_rule" && child.Kind() == "expression_statement"
			childChain := visit(child, childScope, childExpression)
			if child.Equal(receiver) || child.Equal(alternateReceiver) {
				chain = max(chain, childChain)
			}
			if scope.switchResult != nil && (kind == "yield_statement" || scope.arrowResult) {
				*scope.switchResult = max(*scope.switchResult, childChain)
			}
			if statements && child.Kind() == "local_variable_declaration" {
				locals = javaAddPrimitiveLocals(ctx, child, source, primitives, locals)
			}
		}
		if kind == "switch_expression" && scope.switchValue {
			return *scope.switchResult
		}
		if javaCall(kind) {
			chain++
			flow.structure.recordChain(chain, javaBranchSpan(node))
			if chain >= 4 && kind == "method_invocation" {
				if parent, ok := node.Parent(); ok && parent.Kind() == "expression_statement" {
					flow.mvcCandidates = append(flow.mvcCandidates, node)
				}
			}
		}
		return chain
	}
	visit(body, javaFlowScope{logicalGroup: -1}, nil)
	return flow
}

func javaExpression(kind string) bool {
	return strings.HasSuffix(kind, "_expression") || kind == "method_invocation" || kind == "field_access" || kind == "array_access"
}
