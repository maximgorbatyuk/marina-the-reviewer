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
	sites := rustMetricSites{branchBudget: maxTreeNodes, typeAliases: map[string]string{}, semanticTypes: map[branchSpan]*rustTypeScope{}}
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
	proofs, fileEvidence := rustSemanticProof(ctx, source.Content, root, sites.semanticTypes)
	for i := range sites.functions {
		if evidence := proofs[sites.functions[i].start]; evidence != nil {
			sites.functions[i].semantic = *evidence
		}
	}
	result, err := finishTreeMetrics(ctx, source.Content, "", sites.functions, tokens)
	if err != nil || !result.complete {
		return result, err
	}
	result.duplicateLiterals, result.duplicateLiteralReason = rustDuplicateLiterals(ctx, root, source.Content)
	result.duplicateBlockExcluded = sites.duplicateBlockExcluded
	result.style = rustStyleEvidence(ctx, source.Content, root)
	if err := finishTypeParts(ctx, source.Content, sites.types); err != nil {
		return sourceMetrics{}, err
	}
	result.types, result.typeAliases = sites.types, sites.typeAliases
	result.semanticIssues, result.semanticReasons, err = finishSemanticEvidence(ctx, source.Content, fileEvidence)
	return result, err
}

type rustMetricScope struct {
	owner, function string
	values          *rustValueScope
	types           *rustTypeScope
	typePart        int
	typeContainer   transit.Node
	typeImpl        string
	traitImpl       bool
	conditional     bool
}

type rustMetricSites struct {
	functions              []treeMetricSite
	docAttributes          []metricToken
	duplicateBlockExcluded []branchSpan
	branchBudget           int
	types                  []typePart
	typeAliases            map[string]string
	semanticTypes          map[branchSpan]*rustTypeScope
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
	if ctx.Err() != nil || rustComment(kind) {
		return
	}
	if rustMacro(kind) {
		if kind == "macro_invocation" && scope.typePart != 0 {
			part := &sites.types[scope.typePart-1]
			rustLimitTypePart(part, "rust_macro_type_evidence_unavailable", MaxReferencedTypes)
			if parent.Kind() == "declaration_list" && parent.Equal(scope.typeContainer) {
				rustLimitTypePart(part, "rust_macro_type_evidence_unavailable", MaxMethodsPerType)
			}
		}
		return
	}
	switch kind {
	case "use_declaration", "extern_crate_declaration":
		sites.duplicateBlockExcluded = append(sites.duplicateBlockExcluded, branchSpan{node.StartByte(), node.EndByte()})
	case "source_file", "block":
		scope.values = rustBlockValueScope(ctx, source, node, scope.values)
		module := ""
		if scope.types != nil {
			module = scope.types.module
		}
		scope.types = rustTypeDeclarations(ctx, source, node, scope.types, module, kind == "block", scope.conditional, sites.typeAliases)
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
		if kind == "mod_item" {
			if body, ok := node.ChildByFieldName("body"); ok {
				scope.values = rustBlockValueScope(ctx, source, body, nil)
				name, _ := node.ChildByFieldName("name")
				module := rustQualifiedName(scope.types.module, rustName(source, name))
				scope.types = rustTypeDeclarations(ctx, source, body, nil, module, scope.function != "", scope.conditional, sites.typeAliases)
			}
		} else {
			scope.types = scope.types.withParameters(ctx, source, node)
			scope = scope.startType(ctx, source, node, sites)
		}
	case "impl_item":
		scope.types = scope.types.withParameters(ctx, source, node)
		scope = scope.startType(ctx, source, node, sites)
		if typ, ok := node.ChildByFieldName("type"); ok {
			owner := rustTypeText(ctx, source, typ)
			if trait, exists := node.ChildByFieldName("trait"); exists {
				owner = "<" + owner + " as " + rustTypeText(ctx, source, trait) + ">"
			}
			scope.owner = rustQualifiedName(scope.owner, owner)
		}
	case "struct_item", "enum_item", "union_item", "type_item":
		scope.types = scope.types.withParameters(ctx, source, node)
		if kind != "type_item" {
			scope = scope.startType(ctx, source, node, sites)
		}
	case "const_item", "static_item", "const_block":
		if site, ok := rustBranchRegion(ctx, source, node, scope, &sites.branchBudget); ok {
			sites.functions = append(sites.functions, site)
		}
	case "function_signature_item":
		scope.types = scope.types.withParameters(ctx, source, node)
		scope.recordTypeMethod(ctx, source, node, parent, sites)
	case "function_item", "closure_expression", "async_block":
		scope.types = scope.types.withParameters(ctx, source, node)
		if kind == "function_item" {
			scope.recordTypeMethod(ctx, source, node, parent, sites)
		}
		if site, ok := rustFunctionSite(ctx, source, node, parent, scope, &sites.branchBudget); ok {
			sites.functions = append(sites.functions, site)
			scope.function = rustQualifiedName(scope.function, site.name)
		}
	}
	if sites.semanticTypes != nil && (rustCallable(kind) || kind == "source_file" || kind == "block" || kind == "declaration_list") {
		sites.semanticTypes[rustBranchSpan(node)] = scope.types
	}
	scope.recordTypeReference(ctx, source, node, parent, sites)
	for child, gated := range rustBranchChildren(ctx, source, node, scope.conditional) {
		inner := scope
		inner.conditional = gated
		collectRustSites(ctx, source, child, node, inner, sites)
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

func rustFunctionSite(ctx context.Context, source string, node, parent transit.Node, scope rustMetricScope, branchBudget *int) (treeMetricSite, bool) {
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
	flow := measureRustFlow(ctx, source, body, scope.values)
	values := map[RuleID]int{
		MaxParameters: count, MaxCyclomaticComplexity: flow.complexity,
		MaxNestingDepth: flow.nesting, MaxBooleanOperators: flow.booleans,
	}
	flow.structure.addValues(values)
	var ruleReasons map[RuleID]string
	if flow.unresolvedBindings {
		delete(values, MaxLocalVariables)
		ruleReasons = map[RuleID]string{MaxLocalVariables: "rust_pattern_bindings_unresolved"}
	}
	booleanCount, booleanUnknown, booleanReferences := scope.types.booleanParameters(ctx, source, node)
	values[MaxBooleanParameters] = booleanCount
	if scope.conditional && booleanCount+booleanUnknown > 0 {
		delete(values, MaxBooleanParameters)
		booleanReferences = nil
		if ruleReasons == nil {
			ruleReasons = map[RuleID]string{}
		}
		ruleReasons[MaxBooleanParameters] = rustConditionalCompilation
	}
	return treeMetricSite{
		functionMetrics: functionMetrics{
			owner: scope.owner, name: name, signature: signature, parent: scope.function, closure: kind != "function_item",
			values: values, ruleReasons: ruleReasons, booleanUnknown: booleanUnknown, booleanReferences: booleanReferences,
		},
		start: node.StartByte(), end: node.EndByte(), bodyStart: body.StartByte(), bodyEnd: body.EndByte(),
		branches:  collectRustBranches(ctx, source, node, body, branchBudget, scope.conditional),
		callChain: branchSpan{flow.structure.chainSpan.start, flow.structure.chainSpan.end},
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
	if node == (transit.Node{}) {
		return ""
	}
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
	structure                     functionStructure
	unresolvedBindings            bool
}

type rustFlowScope struct {
	nesting, cognitiveDepth, loopDepth, logicalGroup int
	booleanOperators                                 *int
	values                                           *rustValueScope
}

func measureRustFlow(ctx context.Context, source string, body transit.Node, values *rustValueScope) rustFlow {
	flow := rustFlow{complexity: 1}
	nextGroup := 0
	var nearestLoop *rustBreakResult
	labels := map[string]*rustBreakResult{}
	var visit func(node transit.Node, parentKind string, scope rustFlowScope) int
	visit = func(node transit.Node, parentKind string, scope rustFlowScope) int {
		if ctx.Err() != nil {
			return 0
		}
		kind := node.Kind()
		if rustCallable(kind) || rustMacro(kind) || rustComment(kind) {
			return 0
		}
		var localOperators int
		if strings.HasSuffix(kind, "_expression") || kind == "let_chain" {
			if scope.booleanOperators == nil {
				scope.booleanOperators = &localOperators
			}
			if scope.logicalGroup == 0 {
				nextGroup++
				scope.logicalGroup = nextGroup
			}
		} else {
			scope.booleanOperators, scope.logicalGroup = nil, 0
		}
		switch kind {
		case "if_expression":
			flow.complexity++
			if parentKind == "else_clause" {
				flow.structure.cognitive.continuation()
			} else {
				scope.enterControl(&flow)
			}
			scope.booleanOperators, scope.logicalGroup = nil, 0
		case "else_clause":
			if rustFirstNamed(node).Kind() == "block" {
				flow.structure.cognitive.continuation()
			}
		case "loop_expression", "while_expression", "for_expression":
			flow.complexity++
			scope.enterControl(&flow)
			scope.loopDepth++
			flow.structure.nestedLoops = max(flow.structure.nestedLoops, scope.loopDepth)
			scope.booleanOperators, scope.logicalGroup = nil, 0
		case "match_expression":
			scope.enterControl(&flow)
			flow.structure.switchCases = max(flow.structure.switchCases, rustMatchArms(ctx, node))
			scope.booleanOperators, scope.logicalGroup = nil, 0
		case "match_pattern":
			flow.complexity += rustMatchDecisions(node)
			if _, guarded := node.ChildByFieldName("condition"); guarded {
				flow.structure.cognitive.control(scope.cognitiveDepth)
			}
		case "try_expression":
			flow.complexity++
		case "binary_expression":
			if operator, ok := node.ChildByFieldName("operator"); ok && rustBooleanOperator(operator.Kind()) {
				flow.logicalOperator(scope, operator)
			} else {
				scope.logicalGroup = 0
			}
		case "let_chain":
			for child := range node.Children() {
				if rustBooleanOperator(child.Kind()) {
					flow.logicalOperator(scope, child)
				}
			}
		case "array_expression", "tuple_expression":
			scope.booleanOperators, scope.logicalGroup = nil, 0
		case "block":
			scope.values = rustBlockValueScope(ctx, source, node, scope.values)
		case "unary_expression":
			scope.logicalGroup = 0
		case "const_item", "static_item", "const_block", "mod_item", "impl_item", "trait_item":
			return 0
		}
		if scope.booleanOperators != nil {
			flow.booleans = max(flow.booleans, *scope.booleanOperators)
		}
		flow.nesting = max(flow.nesting, scope.nesting)
		var alternative transit.Node
		if kind == "let_declaration" {
			if alt, ok := node.ChildByFieldName("alternative"); ok {
				alternative = alt
				flow.complexity++
				flow.structure.cognitive.control(scope.cognitiveDepth)
			}
		}
		bindings := rustLocalBindings(ctx, source, node, scope.values)
		flow.structure.localVariables += bindings.count
		flow.unresolvedBindings = flow.unresolvedBindings || bindings.unresolved
		var iterable transit.Node
		if kind == "for_expression" {
			if value, ok := node.ChildByFieldName("value"); ok {
				// Rust resolves breaks in the iterator expression before the loop comes into scope.
				iterable = value
				visit(iterable, kind, scope)
			}
		}
		previousLoop := nearestLoop
		isLoop := kind == "loop_expression" || kind == "for_expression" || kind == "while_expression"
		label := ""
		if isLoop || kind == "block" {
			label = rustBlockLabel(source, node)
		}
		previousLabel := labels[label]
		var target *rustBreakResult
		if isLoop || label != "" {
			target = &rustBreakResult{value: kind == "loop_expression" || kind == "block"}
			if isLoop {
				nearestLoop = target
			}
			if label != "" {
				labels[label] = target
			}
		}
		receiver := rustChainReceiver(node)
		var alternateReceiver transit.Node
		if kind == "if_expression" {
			alternateReceiver, _ = node.ChildByFieldName("alternative")
		}
		chain := 0
		index := false
		for child := range node.NamedChildren() {
			if child.Equal(iterable) || rustComment(child.Kind()) {
				continue
			}
			inner := scope
			if child.Equal(alternative) {
				inner.nesting++
				inner.cognitiveDepth++
			}
			if kind == "index_expression" && index {
				inner.booleanOperators, inner.logicalGroup = nil, 0
			}
			index = true
			length := visit(child, kind, inner)
			if kind == "block" {
				chain = length
			} else if kind == "match_block" && child.Kind() == "match_arm" || child.Equal(receiver) || child.Equal(alternateReceiver) {
				chain = max(chain, length)
			}
		}
		if kind == "break_expression" {
			selected := nearestLoop
			if name := rustBlockLabel(source, node); name != "" {
				selected = labels[name]
			}
			if selected != nil && selected.value {
				selected.chain = max(selected.chain, chain)
			}
			return 0
		}
		if isLoop {
			nearestLoop = previousLoop
		}
		if label != "" {
			if previousLabel == nil {
				delete(labels, label)
			} else {
				labels[label] = previousLabel
			}
		}
		if kind == "call_expression" {
			chain++
			flow.structure.recordChain(chain, branchSpan{node.StartByte(), node.EndByte()})
		}
		if target != nil {
			chain = max(chain, target.chain)
		}
		return chain
	}
	visit(body, "", rustFlowScope{values: values})
	return flow
}

func (s *rustFlowScope) enterControl(flow *rustFlow) {
	flow.structure.cognitive.control(s.cognitiveDepth)
	s.cognitiveDepth++
	s.nesting++
}

func (flow *rustFlow) logicalOperator(scope rustFlowScope, operator transit.Node) {
	(*scope.booleanOperators)++
	flow.complexity++
	flow.structure.cognitive.logical(scope.logicalGroup, operator.StartByte(), operator.Kind())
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
