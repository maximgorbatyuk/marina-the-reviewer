package staticanalysis

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/dobbo-ca/gositter"
	csharpgrammar "github.com/dobbo-ca/gositter/grammars/csharp"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const (
	maxCSharpSourceBytes = 1 << 20
	maxCSharpTreeDepth   = 256
	csharpParseStall     = 1024
)

var csharpScriptReference = regexp.MustCompile(`^#[\t ]*(r|load)[\t ]+"([^"\\\r\n]|\\[^\r\n])*"[\t ]*(//[^\r\n]*)?$`)

type csharpScope struct {
	namespace, owner, callable string
	property                   gositter.Node
	typePart                   int
	typeParameters             map[string]bool
	aliases                    *csharpAliases
	style                      csharpStyleScope
}

type csharpMetrics struct {
	ctx                    context.Context
	source                 string
	sites                  []treeMetricSite
	tokens                 []metricToken
	topLevel               []gositter.Node
	topLevelCallables      []gositter.Node
	typeParts              []typePart
	reason                 string
	duplicateLiterals      []duplicateLiteral
	duplicateBlockExcluded []branchSpan
	duplicateLiteralReason string
	styles                 styleEvidence
	testPath               bool
}

func parseCSharpMetrics(ctx context.Context, source *review.SourceSnapshot, suffix string) (sourceMetrics, error) {
	if err := ctx.Err(); err != nil {
		return sourceMetrics{}, err
	}
	if source == nil || len(source.Content) > maxCSharpSourceBytes {
		return sourceMetrics{reason: "structural_budget_limit"}, nil
	}
	if !utf8.ValidString(source.Content) {
		return sourceMetrics{reason: "csharp_syntax_incomplete"}, nil
	}
	parser := gositter.NewParser()
	if err := parser.SetLanguage(csharpgrammar.Language()); err != nil {
		return sourceMetrics{}, err
	}
	// The parser checks forward progress. Bound its input because it cannot receive a context.
	tree := parser.ParseBudget([]byte(source.Content), csharpParseStall)
	if err := ctx.Err(); err != nil {
		return sourceMetrics{}, err
	}
	if tree == nil {
		return sourceMetrics{reason: "structural_budget_limit"}, nil
	}
	defer tree.Close()
	root := tree.RootNode()
	if root.Kind() != "compilation_unit" || root.HasError() && suffix != ".csx" {
		return sourceMetrics{reason: "csharp_syntax_incomplete"}, nil
	}
	m := csharpMetrics{ctx: ctx, source: source.Content, tokens: []metricToken{}, testPath: styleTestPath(source.Path)}
	nodes := root.Children(nil)
	imports := m.csharpNamespaceImports(nodes)
	fileScope := len(nodes)
	for i, node := range nodes {
		if node.Kind() == "file_scoped_namespace_declaration" {
			fileScope = i
			break
		}
	}
	scope := csharpScope{typePart: -1, aliases: m.typeAliases(nodes[:fileScope], nil)}
	_, scope.style.xunitImport = imports["namespace:Xunit"]
	for i, node := range nodes {
		if m.reason != "" || ctx.Err() != nil {
			break
		}
		if node.IsError() && suffix == ".csx" && csharpScriptReferenceBlock(m.source, node) {
			continue
		}
		if node.Kind() == "file_scoped_namespace_declaration" {
			scope.namespace = m.codeName(node.ChildByFieldName("name"))
			scope.aliases = m.typeAliases(nodes[i+1:], scope.aliases)
		}
		if node.Kind() == "global_statement" {
			topLevelScope := scope
			topLevelScope.callable = "top-level statements"
			if csharpKind(node.NamedChild(0)) != "local_function_statement" {
				m.topLevel = append(m.topLevel, node)
			} else {
				m.topLevelCallables = append(m.topLevelCallables, node)
			}
			m.collect(node, topLevelScope, 1)
			continue
		}
		m.collect(node, scope, 1)
	}
	if err := ctx.Err(); err != nil {
		return sourceMetrics{}, err
	}
	if m.reason != "" {
		return sourceMetrics{reason: m.reason}, nil
	}
	if len(m.topLevel) != 0 {
		start := int(m.topLevel[0].StartByte())
		end := int(m.topLevel[len(m.topLevel)-1].EndByte())
		values, callChain := m.flowMetrics(0, m.topLevel...)
		values[MaxBooleanParameters] = 0
		m.sites = append(m.sites, treeMetricSite{
			functionMetrics: functionMetrics{name: "top-level statements", values: values, duplicateSynthetic: true},
			start:           start, end: end, bodyStart: start, bodyEnd: end,
			branches:  m.branchMetrics(gositter.Node{}, append(m.topLevel, m.topLevelCallables...)),
			callChain: callChain,
		})
	}
	if m.reason != "" {
		return sourceMetrics{reason: m.reason}, ctx.Err()
	}
	semantic := collectManagedSemantic(ctx, root, []byte(source.Content), CSharp, csharpSemanticSyntax, m.sites, nil, suffix == ".csx")
	result, err := finishTreeMetrics(ctx, source.Content, "", m.sites, m.tokens)
	if err != nil || !result.complete {
		return result, err
	}
	result.semanticIssues, result.semanticReasons, err = finishSemanticEvidence(ctx, source.Content, semantic)
	if err != nil {
		return sourceMetrics{}, err
	}
	result.types = m.typeParts
	result.typeAliases = imports
	result.duplicateLiterals, result.duplicateLiteralReason = m.duplicateLiterals, m.duplicateLiteralReason
	result.duplicateBlockExcluded = m.duplicateBlockExcluded
	result.style = m.styles
	if m.reason != "" {
		return sourceMetrics{reason: m.reason}, ctx.Err()
	}
	return result, finishTypeParts(ctx, source.Content, result.types)
}

func (m *csharpMetrics) collect(node gositter.Node, scope csharpScope, depth int) {
	if m.reason != "" || m.ctx.Err() != nil {
		return
	}
	if node.Kind() == "comment" {
		m.csharpStyleComment(node)
		return
	}
	if depth > maxCSharpTreeDepth {
		m.reason = "structural_budget_limit"
		return
	}
	if node.IsError() || node.IsMissing() {
		m.reason = "csharp_syntax_incomplete"
		return
	}
	kind := node.Kind()
	if strings.HasPrefix(kind, "preproc_if") {
		m.reason = "csharp_conditional_compilation"
		return
	}
	if strings.HasPrefix(kind, "preproc_") {
		for _, child := range node.NamedChildren(nil) {
			if child.Kind() == "comment" {
				m.csharpStyleComment(child)
			}
		}
		return
	}
	scope.style = m.collectCSharpStyle(node, scope.style, scope.aliases)
	m.recordInitializerBranches(node, scope)
	switch kind {
	case "string_literal", "verbatim_string_literal", "raw_string_literal":
		m.collectDuplicateLiteral(node)
	case "using_directive", "extern_alias_directive", "file_scoped_namespace_declaration":
		m.duplicateBlockExcluded = append(m.duplicateBlockExcluded, branchSpan{int(node.StartByte()), int(node.EndByte())})
	}
	if node.ChildCount() == 0 {
		if node.StartByte() < node.EndByte() {
			m.tokens = append(m.tokens, metricToken{start: int(node.StartByte()), end: int(node.EndByte())})
		}
		return
	}
	switch kind {
	case "namespace_declaration":
		scope.namespace = csharpQualified(scope.namespace, m.codeName(node.ChildByFieldName("name")))
		if body := node.ChildByFieldName("body"); !body.IsNull() {
			declarations := body.NamedChildren(nil)
			scope.aliases = m.typeAliases(declarations, scope.aliases)
			if m.testPath && !scope.style.xunitImport {
				_, scope.style.xunitImport = m.csharpNamespaceImports(declarations)["namespace:Xunit"]
			}
		}
	case "class_declaration", "struct_declaration", "record_declaration", "interface_declaration", "enum_declaration":
		declaredName := m.codeName(node.ChildByFieldName("name"))
		name := declaredName
		if arity := csharpTypeArity(node); arity != 0 {
			name += "`" + strconv.Itoa(arity)
		}
		scope.owner = csharpQualified(scope.owner, name)
		scope.callable = ""
		scope.typeParameters = m.csharpTypeParameters(scope.typeParameters, node)
		scope.typePart = len(m.typeParts)
		m.typeParts = append(m.typeParts, m.csharpTypePart(node, scope))
		if parameters := csharpChild(node, "parameter_list"); !parameters.IsNull() && declaredName != "" {
			count, signature := m.signature(parameters, 0)
			booleans, unknown, references := m.csharpBooleanParameters(parameters, gositter.Node{}, scope)
			m.sites = append(m.sites, treeMetricSite{
				functionMetrics: functionMetrics{
					owner: csharpQualified(scope.namespace, scope.owner), name: declaredName, signature: signature,
					values: map[RuleID]int{MaxParameters: count, MaxBooleanParameters: booleans}, booleanUnknown: unknown,
					bodyReason: "csharp_primary_constructor_body_unavailable", booleanReferences: references,
				},
				start: int(node.StartByte()), end: int(parameters.EndByte()),
			})
		}
	case "property_declaration", "indexer_declaration", "event_declaration":
		scope.property = node
	case "method_declaration", "local_function_statement":
		scope.typeParameters = m.csharpTypeParameters(scope.typeParameters, node)
	}
	m.csharpTypeReferences(node, scope)
	if site, ok := m.functionSite(node, scope); ok {
		m.sites = append(m.sites, site)
		scope.callable = csharpQualified(scope.callable, site.name+"/"+site.signature)
	}
	for _, child := range node.Children(nil) {
		m.collect(child, scope, depth+1)
	}
}

func (m *csharpMetrics) functionSite(node gositter.Node, scope csharpScope) (treeMetricSite, bool) {
	kind := node.Kind()
	name := ""
	var valueParameter bool
	var body, initializer, parameters gositter.Node
	switch kind {
	case "method_declaration", "constructor_declaration", "destructor_declaration", "local_function_statement",
		"operator_declaration", "conversion_operator_declaration", "lambda_expression", "anonymous_method_expression":
		body = node.ChildByFieldName("body")
		parameters = node.ChildByFieldName("parameters")
		name = m.codeName(node.ChildByFieldName("name"))
		switch kind {
		case "constructor_declaration":
			initializer = csharpChild(node, "constructor_initializer")
			for _, child := range node.NamedChildren(nil) {
				if child.Kind() == "modifier" && m.text(child) == "static" {
					name = "static " + name
					break
				}
			}
		case "destructor_declaration":
			name = "~" + name
		case "operator_declaration":
			name = "operator " + m.codeName(node.ChildByFieldName("operator"))
		case "conversion_operator_declaration":
			name = "operator " + m.codeName(node.ChildByFieldName("type"))
		case "lambda_expression":
			name = "lambda"
		case "anonymous_method_expression":
			name = "anonymous method"
			body = csharpChild(node, "block")
			parameters = csharpChild(node, "parameter_list")
		case "method_declaration":
			name = m.codeName(csharpChild(node, "explicit_interface_specifier")) + name
		}
	case "property_declaration", "indexer_declaration":
		body = node.ChildByFieldName("value")
		if csharpKind(body) != "arrow_expression_clause" {
			return treeMetricSite{}, false
		}
		parameters = node.ChildByFieldName("parameters")
		name = m.accessorOwner(node) + ".get"
	case "accessor_declaration":
		body = node.ChildByFieldName("body")
		if scope.property.IsNull() {
			return treeMetricSite{}, false
		}
		parameters = scope.property.ChildByFieldName("parameters")
		accessor := m.codeName(node.ChildByFieldName("name"))
		name = m.accessorOwner(scope.property) + "." + accessor
		valueParameter = accessor == "set" || accessor == "init"
	default:
		return treeMetricSite{}, false
	}
	if body.IsNull() || name == "" {
		return treeMetricSite{}, false
	}
	count, signature := m.signature(parameters, csharpTypeArity(node))
	var valueType gositter.Node
	if valueParameter {
		count++
		valueType = scope.property.ChildByFieldName("type")
	}
	booleans, unknown, references := m.csharpBooleanParameters(parameters, valueType, scope)
	start := int(body.StartByte())
	bodies := []gositter.Node{body}
	if !initializer.IsNull() {
		start = int(initializer.StartByte())
		bodies = append(bodies, initializer)
	}
	values, callChain := m.flowMetrics(count, bodies...)
	values[MaxBooleanParameters] = booleans
	return treeMetricSite{
		functionMetrics: functionMetrics{
			owner: csharpQualified(scope.namespace, scope.owner), name: name, signature: signature, parent: scope.callable,
			closure: kind == "lambda_expression" || kind == "anonymous_method_expression" || kind == "local_function_statement",
			values:  values, booleanUnknown: unknown, booleanReferences: references,
		},
		start: int(node.StartByte()), end: int(node.EndByte()), bodyStart: start, bodyEnd: int(body.EndByte()),
		branches:  m.branchMetrics(parameters, bodies),
		callChain: callChain,
	}, true
}

func (m *csharpMetrics) accessorOwner(node gositter.Node) string {
	if node.Kind() == "indexer_declaration" {
		return "this[]"
	}
	return m.codeName(csharpChild(node, "explicit_interface_specifier")) + m.codeName(node.ChildByFieldName("name"))
}

func csharpQualified(owner, name string) string {
	if owner == "" || name == "" {
		return owner + name
	}
	return owner + "." + name
}

func (m *csharpMetrics) signature(parameters gositter.Node, arity int) (int, string) {
	var signature strings.Builder
	signature.WriteString(strconv.Itoa(arity))
	count := 0
	add := func(kind string, parameterType gositter.Node) {
		count++
		signature.WriteByte(':')
		signature.WriteString(kind)
		m.writeCSharpTokens(&signature, parameterType, true, 0)
	}
	if csharpKind(parameters) == "implicit_parameter" {
		add("value", gositter.Node{})
	} else if !parameters.IsNull() {
		for _, child := range parameters.Children(nil) {
			switch child.Kind() {
			case "parameter":
				kind := "value"
				for _, modifier := range child.NamedChildren(nil) {
					if modifier.Kind() == "modifier" {
						switch m.text(modifier) {
						case "ref", "out", "in":
							kind = "reference"
						}
					}
				}
				add(kind, child.ChildByFieldName("type"))
			case "params":
				// The grammar exposes the final params argument on the parameter list.
				add("value", parameters.ChildByFieldName("type"))
			}
		}
	}
	return count, review.Hash(signature.String())
}

func csharpTypeArity(node gositter.Node) int {
	list := csharpChild(node, "type_parameter_list")
	if list.IsNull() {
		return 0
	}
	count := 0
	for _, child := range list.NamedChildren(nil) {
		if child.Kind() == "type_parameter" {
			count++
		}
	}
	return count
}

func csharpKind(node gositter.Node) string {
	if node.IsNull() {
		return ""
	}
	return node.Kind()
}

func csharpChild(node gositter.Node, kind string) gositter.Node {
	for _, child := range node.NamedChildren(nil) {
		if child.Kind() == kind {
			return child
		}
	}
	return gositter.Node{}
}

func (m *csharpMetrics) text(node gositter.Node) string {
	return m.source[node.StartByte():node.EndByte()]
}

func (m *csharpMetrics) codeName(node gositter.Node) string {
	var name strings.Builder
	m.writeCSharpTokens(&name, node, false, 0)
	return name.String()
}

func (m *csharpMetrics) writeCSharpTokens(out *strings.Builder, node gositter.Node, signature bool, depth int) {
	if node.IsNull() || node.Kind() == "comment" || m.ctx.Err() != nil {
		return
	}
	if depth > maxCSharpTreeDepth {
		m.reason = "structural_budget_limit"
		return
	}
	if node.ChildCount() == 0 {
		spelling := m.text(node)
		if signature {
			out.WriteString(strconv.Itoa(len(spelling)))
			out.WriteByte('.')
		}
		out.WriteString(spelling)
		return
	}
	for _, child := range node.Children(nil) {
		m.writeCSharpTokens(out, child, signature, depth+1)
	}
}

func csharpScriptReferenceBlock(source string, node gositter.Node) bool {
	start, end := int(node.StartByte()), int(node.EndByte())
	lineStart := strings.LastIndexByte(source[:start], '\n') + 1
	if strings.Trim(source[lineStart:start], " \t") != "" {
		return false
	}
	if remainingLine, _, _ := strings.Cut(source[end:], "\n"); strings.Trim(remainingLine, " \t\r") != "" && !strings.HasPrefix(strings.TrimLeft(remainingLine, " \t"), "//") {
		return false
	}
	var directive bool
	for line := range strings.SplitSeq(source[start:end], "\n") {
		line = strings.Trim(line, " \t\r")
		if line == "" || strings.HasPrefix(line, "//") {
			continue
		}
		if !csharpScriptReference.MatchString(line) {
			return false
		}
		directive = true
	}
	return directive
}

type csharpFlow struct {
	complexity, nesting, booleanOperators int
	logicalGroups                         int
	structure                             functionStructure
}

type csharpFlowContext struct {
	logical                                      *int
	nesting, cognitiveDepth, loops, depth, group int
	elseIf                                       bool
}

func (m *csharpMetrics) flowMetrics(parameters int, bodies ...gositter.Node) (map[RuleID]int, branchSpan) {
	flow := csharpFlow{complexity: 1}
	for _, body := range bodies {
		m.measureFlow(body, &flow, csharpFlowContext{group: -1})
	}
	values := map[RuleID]int{
		MaxParameters: parameters, MaxCyclomaticComplexity: flow.complexity,
		MaxNestingDepth: flow.nesting, MaxBooleanOperators: flow.booleanOperators,
	}
	flow.structure.addValues(values)
	return values, flow.structure.chainSpan
}

func (m *csharpMetrics) measureFlow(node gositter.Node, flow *csharpFlow, scope csharpFlowContext) int {
	if m.reason != "" || m.ctx.Err() != nil {
		return 0
	}
	if scope.depth > maxCSharpTreeDepth {
		m.reason = "structural_budget_limit"
		return 0
	}
	kind := node.Kind()
	var alternative gositter.Node
	separateLogicalGroups := false
	switch kind {
	case "lambda_expression", "anonymous_method_expression", "local_function_statement", "class_declaration", "struct_declaration", "record_declaration":
		return 0
	case "if_statement":
		flow.complexity++
		if scope.elseIf {
			flow.structure.cognitive.continuation()
		} else {
			scope.nesting++
			flow.structure.cognitive.control(scope.cognitiveDepth)
			scope.cognitiveDepth++
		}
		alternative = node.ChildByFieldName("alternative")
		if !alternative.IsNull() && alternative.Kind() != "if_statement" {
			flow.structure.cognitive.continuation()
		}
	case "for_statement", "foreach_statement", "while_statement", "do_statement":
		flow.complexity++
		scope.nesting++
		flow.structure.cognitive.control(scope.cognitiveDepth)
		scope.cognitiveDepth++
		scope.loops++
		flow.structure.nestedLoops = max(flow.structure.nestedLoops, scope.loops)
	case "catch_clause", "conditional_expression":
		flow.complexity++
		scope.nesting++
		flow.structure.cognitive.control(scope.cognitiveDepth)
		scope.cognitiveDepth++
	case "switch_statement", "switch_expression":
		scope.nesting++
		flow.structure.cognitive.control(scope.cognitiveDepth)
		scope.cognitiveDepth++
		flow.structure.switchCases = max(flow.structure.switchCases, csharpSwitchBranches(node))
	case "switch_section":
		children := node.Children(nil)
		for i, child := range children {
			if child.Kind() == "case" && !csharpUnguardedCatchAll(children[i+1:], ":") {
				flow.complexity++
			}
		}
	case "switch_expression_arm":
		if !csharpUnguardedCatchAll(node.Children(nil), "=>") {
			flow.complexity++
		}
	case "when_clause", "catch_filter_clause":
		flow.complexity++
		flow.structure.cognitive.control(scope.cognitiveDepth)
	}
	if csharpSharesLogicalExpression(kind) {
		if scope.logical == nil {
			scope.logical = new(int)
		}
		if scope.group < 0 {
			flow.logicalGroups++
			scope.group = flow.logicalGroups
		}
		if kind == "binary_expression" {
			operator := node.ChildByFieldName("operator")
			switch csharpKind(operator) {
			case "&&", "||":
				flow.complexity++
				*scope.logical++
				flow.booleanOperators = max(flow.booleanOperators, *scope.logical)
				flow.structure.cognitive.logical(scope.group, int(operator.StartByte()), operator.Kind())
			default:
				separateLogicalGroups = true
			}
		}
	} else {
		scope.logical = nil
		scope.group = -1
	}
	flow.nesting = max(flow.nesting, scope.nesting)
	flow.structure.localVariables += m.declaredVariables(node, scope.depth)
	chainSource, alternateSource := csharpChainSources(node)
	chain := 0
	scope.depth++
	if separateLogicalGroups {
		scope.group = -1
	}
	for _, child := range node.Children(nil) {
		scope.elseIf = !alternative.IsNull() && child.Equals(alternative) && child.Kind() == "if_statement"
		length := m.measureFlow(child, flow, scope)
		if (!chainSource.IsNull() && child.Equals(chainSource)) ||
			(!alternateSource.IsNull() && child.Equals(alternateSource)) ||
			kind == "switch_expression" && child.Kind() == "switch_expression_arm" {
			chain = max(chain, length)
		}
	}
	switch kind {
	case "invocation_expression", "object_creation_expression", "implicit_object_creation_expression", "constructor_initializer":
		chain++
		flow.structure.recordChain(chain, csharpBranchSpan(node))
	}
	return chain
}

func csharpSwitchBranches(node gositter.Node) int {
	if node.Kind() == "switch_expression" {
		count := 0
		for _, child := range node.NamedChildren(nil) {
			if child.Kind() == "switch_expression_arm" {
				count++
			}
		}
		return count
	}
	count := 0
	for _, section := range node.ChildByFieldName("body").NamedChildren(nil) {
		if section.Kind() != "switch_section" {
			continue
		}
		// A label without statements shares the next section's body.
		children := section.Children(nil)
		for i := len(children) - 1; i >= 0; i-- {
			last := children[i]
			if last.Kind() == "comment" {
				continue
			}
			if last.Kind() != ":" {
				count++
			}
			break
		}
	}
	return count
}

func (m *csharpMetrics) declaredVariables(node gositter.Node, depth int) int {
	switch node.Kind() {
	case "variable_declarator":
		if name := node.ChildByFieldName("name"); !name.IsNull() && name.Kind() == "identifier" {
			return 1
		}
		return m.tupleBindings(csharpChild(node, "tuple_pattern"), depth+1)
	case "foreach_statement":
		left := node.ChildByFieldName("left")
		if csharpKind(left) == "identifier" {
			return 1
		}
		return m.tupleBindings(left, depth+1)
	case "declaration_expression", "declaration_pattern", "recursive_pattern", "list_pattern", "var_pattern":
		if name := node.ChildByFieldName("name"); csharpKind(name) == "identifier" && m.text(name) != "_" {
			return 1
		}
		return m.tupleBindings(csharpChild(node, "parenthesized_variable_designation"), depth+1)
	case "catch_declaration":
		if csharpKind(node.ChildByFieldName("name")) == "identifier" {
			return 1
		}
	}
	return 0
}

func (m *csharpMetrics) tupleBindings(pattern gositter.Node, depth int) int {
	if pattern.IsNull() || m.reason != "" || m.ctx.Err() != nil {
		return 0
	}
	if depth > maxCSharpTreeDepth {
		m.reason = "structural_budget_limit"
		return 0
	}
	switch csharpKind(pattern) {
	case "identifier":
		return 1
	case "tuple_pattern", "parenthesized_variable_designation":
		count := 0
		for _, child := range pattern.NamedChildren(nil) {
			count += m.tupleBindings(child, depth+1)
		}
		return count
	default:
		return 0
	}
}

func csharpChainSources(node gositter.Node) (receiver, alternate gositter.Node) {
	switch node.Kind() {
	case "invocation_expression":
		receiver = node.ChildByFieldName("function")
	case "member_access_expression", "element_access_expression":
		receiver = node.ChildByFieldName("expression")
	case "conditional_access_expression":
		receiver = node.ChildByFieldName("condition")
	case "conditional_expression":
		receiver = node.ChildByFieldName("consequence")
		alternate = node.ChildByFieldName("alternative")
	case "binary_expression":
		if csharpKind(node.ChildByFieldName("operator")) == "??" {
			receiver = node.ChildByFieldName("left")
			alternate = node.ChildByFieldName("right")
		}
	case "switch_expression_arm":
		value := false
		for _, child := range node.Children(nil) {
			if value && child.IsNamed() && child.Kind() != "comment" {
				receiver = child
				break
			}
			value = value || child.Kind() == "=>"
		}
	case "cast_expression":
		receiver = node.ChildByFieldName("value")
	case "as_expression":
		receiver = node.ChildByFieldName("left")
	case "postfix_unary_expression":
		for _, child := range node.Children(nil) {
			if child.Kind() == "!" {
				receiver = node.NamedChild(0)
				break
			}
		}
	case "parenthesized_expression", "await_expression", "checked_expression":
		for _, child := range node.NamedChildren(nil) {
			if child.Kind() != "comment" {
				receiver = child
				break
			}
		}
	}
	return receiver, alternate
}

func csharpUnguardedCatchAll(children []gositter.Node, delimiter string) bool {
	var matched bool
	for _, child := range children {
		switch child.Kind() {
		case "comment":
			continue
		case delimiter:
			return matched
		}
		if matched {
			return false
		}
		matched = csharpCatchAllPattern(child)
		if !matched {
			return false
		}
	}
	return false
}

func csharpCatchAllPattern(node gositter.Node) bool {
	for range maxCSharpTreeDepth {
		switch csharpKind(node) {
		case "discard", "var_pattern":
			return true
		case "declaration_pattern":
			return csharpKind(node.ChildByFieldName("type")) == "implicit_type" && csharpKind(node.ChildByFieldName("name")) == "identifier"
		case "parenthesized_pattern":
			var pattern gositter.Node
			for _, child := range node.NamedChildren(nil) {
				if child.Kind() == "comment" {
					continue
				}
				if !pattern.IsNull() {
					return false
				}
				pattern = child
			}
			node = pattern
		default:
			return false
		}
	}
	return false
}

func csharpSharesLogicalExpression(kind string) bool {
	switch kind {
	case "binary_expression", "parenthesized_expression", "prefix_unary_expression", "postfix_unary_expression", "cast_expression",
		"assignment_expression", "member_access_expression", "element_access_expression", "conditional_access_expression", "invocation_expression",
		"is_pattern_expression", "is_expression", "as_expression", "await_expression", "checked_expression":
		return true
	default:
		return false
	}
}
