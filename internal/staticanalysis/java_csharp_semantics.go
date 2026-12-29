package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"iter"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/dobbo-ca/gositter"
	"github.com/xo/transit"
)

type managedSyntax[N any] struct {
	kind     func(N) string
	span     func(N) branchSpan
	field    func(N, string) N
	named    func(N) iter.Seq[N]
	children func(N) iter.Seq[N]
}

var javaSemanticSyntax = managedSyntax[transit.Node]{
	kind: func(n transit.Node) string {
		if n == (transit.Node{}) {
			return ""
		}
		return n.Kind()
	},
	span: func(n transit.Node) branchSpan {
		if n == (transit.Node{}) {
			return branchSpan{}
		}
		return javaBranchSpan(n)
	},
	field: func(n transit.Node, name string) transit.Node {
		if n == (transit.Node{}) {
			return n
		}
		child, _ := n.ChildByFieldName(name)
		return child
	},
	named: transit.Node.NamedChildren, children: transit.Node.Children,
}

var csharpSemanticSyntax = managedSyntax[gositter.Node]{
	kind: csharpKind, span: csharpBranchSpan, field: gositter.Node.ChildByFieldName,
	named: func(n gositter.Node) iter.Seq[gositter.Node] { return slices.Values(n.NamedChildren(nil)) },
	children: func(n gositter.Node) iter.Seq[gositter.Node] {
		return slices.Values(n.Children(nil))
	},
}

type managedBinding struct {
	key                       string
	location                  branchSpan
	owner                     *managedCallable
	local, read, boolean      bool
	unknown, addressSensitive bool
}

type managedScope struct {
	parent *managedScope
	values map[string]*managedBinding
	key    string
}

func (s *managedScope) lookup(name string) *managedBinding {
	for ; s != nil; s = s.parent {
		if binding := s.values[name]; binding != nil {
			return binding
		}
	}
	return nil
}

type managedPendingFact struct {
	rule         RuleID
	where        branchSpan
	key, message string
}

type managedCallable struct {
	evidence               *semanticEvidence
	flow                   []managedPendingFact
	labels                 bool
	possiblyExpressionTree bool
}

type managedControl uint8

const (
	managedContinues managedControl = iota
	managedExitsFunction
	managedThrows
	managedExitsRegion
)

func managedMergeExits(left, right managedControl) managedControl {
	if left == managedContinues || right == managedContinues {
		return managedContinues
	}
	return max(left, right)
}

type managedImporter struct {
	alias, key string
	where      branchSpan
}

type managedScanner[N any] struct {
	ctx        context.Context
	source     []byte
	lang       Language
	syntax     managedSyntax[N]
	sites      map[int]*managedCallable
	file       semanticEvidence
	bindings   []*managedBinding
	imports    []managedImporter
	namesUsed  map[string]bool
	remaining  int
	fileBytes  int
	top        *managedCallable
	topScope   managedScope
	siteOffset func(int) int
	script     bool
}

func collectManagedSemantic[N any](ctx context.Context, root N, source []byte, language Language, syntax managedSyntax[N], sites []treeMetricSite, relocate func(int) int, script bool) semanticEvidence {
	scan := managedScanner[N]{
		ctx: ctx, source: source, lang: language, syntax: syntax,
		sites: map[int]*managedCallable{}, namesUsed: map[string]bool{}, remaining: 1 << 19, fileBytes: 16 << 20,
		siteOffset: relocate, script: script,
	}
	for i := range sites {
		site := &sites[i]
		if site.bodyReason != "" {
			continue
		}
		callable := &managedCallable{evidence: &site.semantic}
		if site.name == "top-level statements" {
			scan.top = callable
			if script {
				callable.evidence.limitRule(UnusedVariable, "csharp_script_variable_scope_unresolved")
			}
		}
		scan.sites[site.start] = callable
	}
	scan.walk(root, "", &managedScope{}, nil, managedWalk{}, 0)
	if scan.remaining > 0 && ctx.Err() == nil {
		for _, binding := range scan.bindings {
			if script && binding.owner == scan.top {
				continue
			}
			if binding.local && !binding.read && !binding.unknown && binding.owner != nil {
				binding.owner.evidence.record(UnusedVariable, binding.location, binding.key, "This local variable is never read within its scope")
			}
		}
		for _, declaration := range scan.imports {
			short, attribute := strings.CutSuffix(declaration.alias, "Attribute")
			if language == CSharp && attribute && scan.namesUsed[short] {
				continue
			}
			if !scan.namesUsed[declaration.alias] {
				scan.file.record(UnusedImport, declaration.where, declaration.key, "This explicit import is never referenced in this file")
			}
		}
	}
	for _, site := range scan.sites {
		if site.labels {
			site.evidence.limitRule(UnreachableCode, "managed_label_flow_unresolved")
			site.evidence.limitRule(UnnecessaryElse, "managed_label_flow_unresolved")
		} else if scan.remaining > 0 {
			for _, fact := range site.flow {
				site.evidence.record(fact.rule, fact.where, fact.key, fact.message)
			}
		}
		if scan.remaining <= 0 {
			for _, rule := range []RuleID{UnreachableCode, SelfAssignment, UnusedVariable, RedundantBooleanComparison, UnnecessaryElse} {
				site.evidence.limitRule(rule, "managed_semantic_scan_limit")
			}
		}
		if relocate != nil {
			site.evidence.relocate(relocate)
		}
	}
	if scan.remaining <= 0 {
		scan.file.limitRule(UnusedImport, "managed_semantic_scan_limit")
	}
	if relocate != nil {
		scan.file.relocate(relocate)
	}
	return scan.file
}

type managedWalk struct {
	noValueUse, implicitRead, isParameter, isLocal bool
	boolean, addressSensitive, conditional         bool
	branchContext                                  string
}

func (s *managedScanner[N]) text(node N) string {
	span := s.syntax.span(node)
	if span.start < 0 || span.end > len(s.source) || span.start >= span.end {
		return ""
	}
	return string(s.source[span.start:span.end])
}

func (s *managedScanner[N]) identifier(node N) string {
	name := s.text(node)
	if s.lang != CSharp {
		return name
	}
	name = strings.TrimPrefix(name, "@")
	if !strings.ContainsRune(name, '\\') && !strings.ContainsFunc(name, func(r rune) bool { return unicode.Is(unicode.Cf, r) }) {
		return name
	}
	var normalized strings.Builder
	for len(name) != 0 {
		r, width := utf8.DecodeRuneInString(name)
		if r == '\\' {
			if len(name) < 2 {
				return ""
			}
			switch name[1] {
			case 'u':
				width = 6
			case 'U':
				width = 10
			default:
				return ""
			}
			if len(name) < width {
				return ""
			}
			value, err := strconv.ParseUint(name[2:width], 16, 32)
			r = rune(value)
			if err != nil || !utf8.ValidRune(r) {
				return ""
			}
		}
		if !unicode.Is(unicode.Cf, r) {
			normalized.WriteRune(r)
		}
		name = name[width:]
	}
	return normalized.String()
}

func (s *managedScanner[N]) same(left, right N) bool {
	return s.syntax.kind(left) != "" && s.syntax.kind(right) != "" && s.syntax.span(left) == s.syntax.span(right)
}

func (s *managedScanner[N]) fingerprint(node N) string {
	hash := sha256.New()
	var write func(N)
	write = func(current N) {
		if s.remaining <= 0 || s.ctx.Err() != nil {
			return
		}
		s.remaining--
		kind := s.syntax.kind(current)
		if kind == "" || kind == "comment" || javaComment(kind) {
			return
		}
		leaf := true
		for child := range s.syntax.children(current) {
			leaf = false
			write(child)
			if s.remaining <= 0 {
				return
			}
		}
		if leaf {
			spelling := s.text(current)
			s.fileBytes -= len(spelling)
			if s.fileBytes < 0 {
				s.remaining = 0
				return
			}
			_, _ = io.WriteString(hash, kind)
			_, _ = io.WriteString(hash, "\x00")
			_, _ = io.WriteString(hash, spelling)
			_, _ = io.WriteString(hash, "\x00")
		}
	}
	write(node)
	return hex.EncodeToString(hash.Sum(nil))
}

func (s *managedScanner[N]) bind(scope *managedScope, name N, owner *managedCallable, options managedWalk, unknown bool) {
	if s.syntax.kind(name) != "identifier" {
		return
	}
	spelling := s.identifier(name)
	if spelling == "" || spelling == "_" {
		return
	}
	if scope.values == nil {
		scope.values = map[string]*managedBinding{}
	}
	if old := scope.values[spelling]; old != nil {
		old.unknown, unknown = true, true
	}
	binding := &managedBinding{
		location: s.syntax.span(name), owner: owner, local: options.isLocal && !options.implicitRead,
		boolean: options.boolean, addressSensitive: options.addressSensitive,
		key: scope.key + "\x00" + options.branchContext + "\x00" + spelling, unknown: unknown,
	}
	scope.values[spelling] = binding
	s.bindings = append(s.bindings, binding)
}

func (s *managedScanner[N]) boolType(typ, declaration N) bool {
	if s.syntax.kind(s.syntax.field(declaration, "dimensions")) != "" {
		return false
	}
	if s.lang == Java {
		return s.syntax.kind(typ) == "boolean_type"
	}
	return s.syntax.kind(typ) == "predefined_type" && s.text(typ) == "bool"
}

func (s *managedScanner[N]) syntaxHas(node N, kinds ...string) bool {
	for child := range s.syntax.children(node) {
		if slices.Contains(kinds, s.syntax.kind(child)) {
			return true
		}
	}
	return false
}

func managedTypeBoundary(kind string) bool {
	switch kind {
	case "class_declaration", "struct_declaration", "interface_declaration", "record_declaration", "enum_declaration", "annotation_type_declaration", "class_body", "enum_body", "interface_body", "annotation_type_body":
		return true
	}
	return false
}

func managedCallableKind(kind string) bool {
	switch kind {
	case "method_declaration", "constructor_declaration", "compact_constructor_declaration", "destructor_declaration", "local_function_statement", "operator_declaration", "conversion_operator_declaration", "lambda_expression", "anonymous_method_expression", "property_declaration", "indexer_declaration", "accessor_declaration", "global_statement":
		return true
	}
	return false
}

func managedControlBlock(kind string) bool {
	return kind == "block" || kind == "constructor_body" || kind == "switch_block_statement_group" || kind == "switch_section"
}

func managedScopeBlock(kind string) bool {
	switch kind {
	case "block", "constructor_body", "for_statement", "enhanced_for_statement", "foreach_statement", "catch_clause", "try_with_resources_statement", "using_statement", "switch_block", "switch_section", "switch_expression_arm":
		return true
	}
	return false
}

func (s *managedScanner[N]) walk(node N, parent string, scope *managedScope, owner *managedCallable, options managedWalk, depth int) managedControl {
	if s.remaining <= 0 || s.ctx.Err() != nil || depth > maxTreeDepth {
		s.remaining = 0
		return managedContinues
	}
	s.remaining--
	kind := s.syntax.kind(node)
	if kind == "" || kind == "comment" || javaComment(kind) {
		return managedContinues
	}
	if kind == "import_declaration" || kind == "using_directive" {
		s.readImport(node)
		return managedContinues
	}
	if kind == "identifier" || kind == "type_identifier" {
		name := s.identifier(node)
		s.namesUsed[name] = true
		if kind == "identifier" && !options.noValueUse {
			if binding := scope.lookup(name); binding != nil {
				binding.read = true
				binding.addressSensitive = binding.addressSensitive || options.addressSensitive
			}
		}
		return managedContinues
	}
	if managedTypeBoundary(kind) {
		if owner != nil {
			owner.evidence.limitRule(UnusedVariable, "managed_capture_scope_unresolved")
			for frame := scope; frame != nil; frame = frame.parent {
				for _, binding := range frame.values {
					binding.unknown = true
				}
			}
		}
		owner, scope = nil, &managedScope{}
	}
	if kind == "global_statement" && s.top != nil {
		owner, scope = s.top, &s.topScope
		options = managedWalk{}
	} else if managedCallableKind(kind) {
		start := s.syntax.span(node).start
		if s.siteOffset != nil {
			start = s.siteOffset(start)
		}
		if target := s.sites[start]; target != nil {
			owner = target
			if s.lang == CSharp && kind == "lambda_expression" {
				// A statement lambda cannot be converted to an expression tree.
				owner.possiblyExpressionTree = s.syntax.kind(s.syntax.field(node, "body")) != "block"
			}
			scope = &managedScope{parent: scope}
			options = managedWalk{}
			param := s.syntax.field(node, "parameters")
			if kind == "lambda_expression" && s.syntax.kind(param) == "identifier" {
				s.bind(scope, param, owner, managedWalk{}, false)
			}
		}
	}
	if managedScopeBlock(kind) {
		key := scope.key + "/" + parent + "/" + kind
		if condition := s.syntax.field(node, "condition"); s.syntax.kind(condition) != "" {
			key += "/" + s.fingerprint(condition)
		}
		scope = &managedScope{parent: scope, key: key}
	}
	if owner != nil && (kind == "labeled_statement" || kind == "goto_statement") {
		owner.labels = true
	}
	if kind == "assignment_expression" && owner != nil {
		s.assignment(node, scope, owner, options.branchContext)
	}
	if kind == "binary_expression" && owner != nil {
		s.booleanComparison(node, scope, owner)
	}
	name := s.syntax.field(node, "name")
	if kind == "foreach_statement" {
		name = s.syntax.field(node, "left")
	}
	typ, body := s.syntax.field(node, "type"), s.syntax.field(node, "body")
	switch kind {
	case "local_variable_declaration", "local_declaration_statement", "variable_declaration":
		options.isLocal = options.isLocal || owner != nil && (kind != "variable_declaration" || parent == "for_statement" || parent == "using_statement" || parent == "fixed_statement")
		options.implicitRead = options.implicitRead || s.syntaxHas(node, "using") || parent == "using_statement" || parent == "fixed_statement"
		if s.syntax.kind(typ) != "" {
			options.boolean = s.boolType(typ, node)
			options.addressSensitive = s.syntax.kind(typ) == "ref_type" || s.text(typ) == "dynamic"
		}
	case "variable_declarator":
		if options.isLocal && owner != nil {
			if s.syntax.kind(name) != "identifier" {
				s.unsupportedBinding(scope, owner)
			} else {
				options.boolean = options.boolean && s.syntax.kind(s.syntax.field(node, "dimensions")) == ""
				s.bind(scope, name, owner, options, false)
			}
		}
	case "formal_parameter", "spread_parameter", "parameter", "implicit_parameter", "catch_formal_parameter", "catch_declaration", "resource":
		if owner != nil {
			options.boolean = kind != "spread_parameter" && s.boolType(typ, node)
			options.isLocal = false
			options.addressSensitive = s.syntax.kind(typ) == "ref_type" || s.text(typ) == "dynamic"
			for child := range s.syntax.named(node) {
				if s.syntax.kind(child) == "modifier" && slices.Contains([]string{"ref", "in", "out"}, s.text(child)) {
					options.addressSensitive = true
				}
			}
			if kind == "implicit_parameter" && s.syntax.kind(name) == "" {
				for child := range s.syntax.named(node) {
					if s.syntax.kind(child) == "identifier" {
						name = child
						break
					}
				}
			}
			s.bind(scope, name, owner, options, false)
		}
	case "enhanced_for_statement", "foreach_statement":
		if owner != nil && s.syntax.kind(name) != "identifier" {
			s.unsupportedBinding(scope, owner)
		}
	case "declaration_expression", "declaration_pattern", "type_pattern", "record_pattern", "var_pattern", "recursive_pattern", "list_pattern", "instanceof_expression":
		if owner != nil && (kind != "instanceof_expression" || s.syntax.kind(name) != "" || s.syntax.kind(s.syntax.field(node, "pattern")) != "") {
			if s.syntax.kind(name) == "identifier" {
				s.bind(scope, name, owner, managedWalk{}, true)
			}
			s.unsupportedBinding(scope, owner)
		}
	}
	sequence := managedControlBlock(kind)
	var exit, thenExit, elseExit managedControl
	var unreachableKey string
	var tryExit, catchExit, finallyExit managedControl
	var hasCatch bool
	condition := s.syntax.field(node, "condition")
	alternative, consequence := s.syntax.field(node, "alternative"), s.syntax.field(node, "consequence")
	var branchSite string
	if kind == "if_statement" && owner != nil {
		branchSite = s.fingerprint(condition)
	}
	for child := range s.syntax.named(node) {
		childKind := s.syntax.kind(child)
		if childKind == "comment" || javaComment(childKind) {
			continue
		}
		childOptions := options
		if branchSite != "" {
			var role string
			if s.same(child, consequence) {
				role = "then"
			} else if s.same(child, alternative) {
				role = "else"
			}
			if role != "" {
				key := sha256.Sum256([]byte(options.branchContext + ":" + branchSite + ":" + role))
				childOptions.branchContext = hex.EncodeToString(key[:])
			}
		}
		childOptions.noValueUse = options.noValueUse || s.skipValueUse(node, child, kind, name, typ)
		childOptions.isParameter = kind == "inferred_parameters"
		if kind == "catch_clause" || kind == "finally_clause" || kind == "try_statement" || kind == "try_with_resources_statement" {
			childOptions.conditional = true
		}
		if kind == "ref_expression" || kind == "argument" && s.syntaxHas(node, "ref", "out", "in") {
			childOptions.addressSensitive = true
		} else if kind != "variable_declaration" && kind != "local_variable_declaration" {
			childOptions.addressSensitive = false
		}
		if childOptions.isParameter && owner != nil {
			s.bind(scope, child, owner, managedWalk{}, false)
			childOptions.noValueUse = true
		}
		if (kind == "foreach_statement" || kind == "enhanced_for_statement") && s.same(child, body) && owner != nil && s.syntax.kind(name) == "identifier" {
			s.bind(scope, name, owner, managedWalk{isLocal: true, boolean: s.boolType(typ, node), branchContext: options.branchContext}, false)
		}
		if sequence && exit != managedContinues && owner != nil && childKind != "switch_label" {
			owner.flow = append(owner.flow, managedPendingFact{UnreachableCode, s.syntax.span(child), scope.key + unreachableKey + s.fingerprint(child), "No execution path reaches this statement after the preceding exit"})
		}
		childExit := s.walk(child, kind, scope, owner, childOptions, depth+1)
		if sequence && exit == managedContinues && childExit != managedContinues {
			exit, unreachableKey = childExit, s.fingerprint(child)
		}
		switch kind {
		case "if_statement":
			if s.same(child, consequence) {
				thenExit = childExit
			}
			if s.same(child, alternative) {
				elseExit = childExit
			}
		case "try_statement", "try_with_resources_statement":
			if s.same(child, body) {
				tryExit = childExit
			}
			if childKind == "catch_clause" {
				if !hasCatch {
					catchExit = childExit
				} else {
					catchExit = managedMergeExits(catchExit, childExit)
				}
				hasCatch = true
			}
			if childKind == "finally_clause" {
				finallyExit = childExit
			}
		case "catch_clause", "finally_clause", "synchronized_statement", "lock_statement", "using_statement", "checked_statement":
			if childKind == "block" || s.same(child, body) {
				exit = childExit
			}
		}
	}
	switch kind {
	case "return_statement":
		return managedExitsFunction
	case "throw_statement":
		return managedThrows
	case "break_statement", "continue_statement", "goto_statement":
		return managedExitsRegion
	case "yield_statement":
		if s.lang == Java {
			return managedExitsRegion
		}
		if s.syntaxHas(node, "break") {
			return managedExitsFunction
		}
	case "if_statement":
		if owner != nil && s.syntax.kind(alternative) == "block" && s.syntax.kind(consequence) == "block" &&
			(thenExit == managedExitsFunction || thenExit == managedThrows && !options.conditional) {
			for child := range s.syntax.children(node) {
				if s.syntax.kind(child) == "else" {
					owner.flow = append(owner.flow, managedPendingFact{UnnecessaryElse, s.syntax.span(child), scope.key + s.fingerprint(condition), "The preceding branch always exits; the following block can keep its own scope without else"})
					break
				}
			}
		}
		return managedMergeExits(thenExit, elseExit)
	case "try_statement", "try_with_resources_statement":
		if finallyExit != managedContinues {
			return finallyExit
		}
		if hasCatch {
			return managedMergeExits(tryExit, catchExit)
		}
		return tryExit
	case "switch_section", "switch_block_statement_group":
		return managedContinues
	}
	return exit
}

func (s *managedScanner[N]) unsupportedBinding(scope *managedScope, owner *managedCallable) {
	owner.evidence.limitRule(UnusedVariable, "managed_binding_scope_unresolved")
	for frame := scope; frame != nil; frame = frame.parent {
		for _, binding := range frame.values {
			if s.remaining <= 0 {
				return
			}
			s.remaining--
			if !binding.read {
				binding.unknown = true
			}
		}
	}
}

func (s *managedScanner[N]) skipValueUse(node, child N, kind string, name, typ N) bool {
	if s.same(child, typ) || s.same(child, name) && kind != "invocation_expression" && kind != "member_binding_expression" {
		return true
	}
	switch kind {
	case "assignment_expression":
		return s.syntax.kind(s.syntax.field(node, "operator")) == "=" && s.same(child, s.syntax.field(node, "left")) && s.syntax.kind(child) == "identifier"
	case "package_declaration", "namespace_declaration", "file_scoped_namespace_declaration":
		return s.syntax.kind(child) != "declaration_list"
	case "global_statement":
		return false
	case "labeled_statement", "break_statement", "continue_statement", "goto_statement", "scoped_identifier", "qualified_name", "generic_name", "type_argument_list", "array_type", "nullable_type":
		return s.syntax.kind(child) == "identifier"
	case "field_access":
		return s.same(child, s.syntax.field(node, "field"))
	case "lambda_expression":
		return s.syntax.kind(child) == "identifier" && s.same(child, s.syntax.field(node, "parameters"))
	}
	return false
}

func (s *managedScanner[N]) assignment(node N, scope *managedScope, owner *managedCallable, branchContext string) {
	if s.syntax.kind(s.syntax.field(node, "operator")) != "=" {
		return
	}
	left, right := s.syntax.field(node, "left"), s.syntax.field(node, "right")
	if s.syntax.kind(left) == "identifier" && s.syntax.kind(right) == "identifier" {
		name := s.identifier(left)
		if name == "" || name != s.identifier(right) || name == "_" {
			return
		}
		if binding := scope.lookup(name); binding != nil && !binding.unknown && !binding.addressSensitive {
			owner.evidence.record(SelfAssignment, s.syntax.span(node), binding.key+"\x00"+branchContext, "Both sides of this assignment resolve to the same local binding")
			return
		}
	} else if spelling := s.text(left); spelling == "" || spelling != s.text(right) {
		return
	}
	owner.evidence.limitRule(SelfAssignment, "managed_assignment_binding_unresolved")
}

func (s *managedScanner[N]) booleanComparison(node N, scope *managedScope, owner *managedCallable) {
	op := s.syntax.kind(s.syntax.field(node, "operator"))
	if op != "==" && op != "!=" {
		return
	}
	left, right := s.syntax.field(node, "left"), s.syntax.field(node, "right")
	if s.literalBoolean(left) {
		left, right = right, left
	}
	if !s.literalBoolean(right) || s.literalBoolean(left) {
		return
	}
	if owner.possiblyExpressionTree {
		owner.evidence.limitRule(RedundantBooleanComparison, "csharp_expression_tree_target_unresolved")
		return
	}
	for s.syntax.kind(left) == "parenthesized_expression" {
		var child N
		for item := range s.syntax.named(left) {
			if s.syntax.kind(item) != "comment" && !javaComment(s.syntax.kind(item)) {
				child = item
				break
			}
		}
		left = child
	}
	if s.syntax.kind(left) == "identifier" {
		if binding := scope.lookup(s.identifier(left)); binding != nil && binding.boolean && !binding.unknown && !binding.addressSensitive {
			owner.evidence.record(RedundantBooleanComparison, s.syntax.span(node), binding.key+op+s.text(right), "This comparison can be expressed directly using its proven primitive Boolean operand")
			return
		}
	}
	owner.evidence.limitRule(RedundantBooleanComparison, "managed_boolean_type_unresolved")
}

func (s *managedScanner[N]) literalBoolean(node N) bool {
	kind := s.syntax.kind(node)
	return kind == "true" || kind == "false" || kind == "boolean_literal"
}

func (s *managedScanner[N]) readImport(node N) {
	if s.lang == Java {
		if s.syntaxHas(node, "static", "asterisk", "*") {
			s.file.limitRule(UnusedImport, "java_import_scope_unresolved")
			return
		}
		for child := range s.syntax.named(node) {
			if s.syntax.kind(child) == "scoped_identifier" {
				name := s.text(s.syntax.field(child, "name"))
				if name != "" {
					s.imports = append(s.imports, managedImporter{name, javaQualifiedName("import", s.fingerprint(child)), s.syntax.span(node)})
					return
				}
			}
		}
		s.file.limitRule(UnusedImport, "java_import_scope_unresolved")
		return
	}
	if s.script {
		s.file.limitRule(UnusedImport, "csharp_script_import_context_unresolved")
		return
	}
	s.markUsingReferences(node, s.syntax.field(node, "name"), 0)
	name := s.identifier(s.syntax.field(node, "name"))
	if name == "" || s.syntaxHas(node, "global", "static", "unsafe") {
		s.file.limitRule(UnusedImport, "csharp_import_scope_unresolved")
		return
	}
	s.imports = append(s.imports, managedImporter{name, name + ":" + s.fingerprint(node), s.syntax.span(node)})
}

func (s *managedScanner[N]) markUsingReferences(node, declaration N, depth int) {
	if s.remaining <= 0 || depth > maxTreeDepth || s.ctx.Err() != nil || s.same(node, declaration) {
		return
	}
	s.remaining--
	if s.syntax.kind(node) == "identifier" {
		s.namesUsed[s.identifier(node)] = true
		return
	}
	for child := range s.syntax.named(node) {
		s.markUsingReferences(child, declaration, depth+1)
	}
}
