package staticanalysis

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
)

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

type managedWalk struct {
	noValueUse, implicitRead, isParameter, isLocal bool
	boolean, addressSensitive, conditional         bool
	branchContext                                  string
	javaCaptureUncertain, javaScopeAfterIf         bool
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
		if s.lang == Java {
			if kind == "type_identifier" {
				s.javaStaticUses[name] = true
			} else if !options.noValueUse {
				s.recordJavaStaticUse(scope, name, false)
			}
		}
		if kind == "identifier" && !options.noValueUse {
			if binding := s.readBinding(scope, name); binding != nil {
				binding.read = true
				binding.addressSensitive = binding.addressSensitive || options.addressSensitive
			}
		}
		return managedContinues
	}
	scope, owner, options = s.enterNodeScope(node, kind, parent, scope, owner, options)
	s.recordNodeEvidence(node, kind, scope, owner, options)
	fields := s.nodeFields(node, kind)
	options = s.bindNode(node, kind, parent, &fields, scope, owner, options)
	return s.walkChildren(node, kind, fields, scope, owner, options, depth)
}

func (s *managedScanner[N]) enterNodeScope(
	node N, kind, parent string, scope *managedScope, owner *managedCallable, options managedWalk,
) (*managedScope, *managedCallable, managedWalk) {
	if managedTypeBoundary(kind) {
		if s.lang == Java {
			scope = s.enterJavaType(node, kind, scope, options.javaCaptureUncertain)
			options.javaCaptureUncertain = false
			owner = nil
		} else {
			limitManagedCaptures(scope, owner)
			owner, scope = nil, &managedScope{}
		}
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
	if s.lang == Java && (kind == "switch_rule" || kind == "switch_block_statement_group") {
		scope = s.javaSwitchPatternScope(node, scope, owner)
	}
	return scope, owner, options
}

func limitManagedCaptures(scope *managedScope, owner *managedCallable) {
	if owner != nil {
		owner.evidence.limitRule(UnusedVariable, "managed_capture_scope_unresolved")
		for frame := scope; frame != nil; frame = frame.parent {
			for _, binding := range frame.values {
				binding.unknown = true
			}
		}
	}
}

func (s *managedScanner[N]) recordNodeEvidence(
	node N, kind string, scope *managedScope, owner *managedCallable, options managedWalk,
) {
	if owner != nil && (kind == "labeled_statement" || kind == "goto_statement") {
		owner.labels = true
	}
	if kind == "assignment_expression" && owner != nil {
		s.assignment(node, scope, owner, options.branchContext)
	}
	if s.lang == Java && kind == "assignment_expression" {
		if left := s.syntax.field(node, "left"); s.syntax.kind(left) == "identifier" {
			s.recordJavaStaticUse(scope, s.identifier(left), false)
		}
	}
	if s.lang == Java && kind == "method_invocation" && s.syntax.kind(s.syntax.field(node, "object")) == "" {
		s.recordJavaStaticUse(scope, s.identifier(s.syntax.field(node, "name")), true)
	}
	if kind == "binary_expression" && owner != nil {
		s.booleanComparison(node, scope, owner)
	}
}

type managedNodeFields[N managedNode] struct {
	name, typ, body, condition, alternative, consequence N
}

func (s *managedScanner[N]) nodeFields(node N, kind string) managedNodeFields[N] {
	name := s.syntax.field(node, "name")
	if kind == "foreach_statement" {
		name = s.syntax.field(node, "left")
	}
	return managedNodeFields[N]{
		name: name, typ: s.syntax.field(node, "type"), body: s.syntax.field(node, "body"),
		condition: s.syntax.field(node, "condition"), alternative: s.syntax.field(node, "alternative"),
		consequence: s.syntax.field(node, "consequence"),
	}
}

func (s *managedScanner[N]) bindNode(
	node N, kind, parent string, fields *managedNodeFields[N],
	scope *managedScope, owner *managedCallable, options managedWalk,
) managedWalk {
	name, typ := fields.name, fields.typ
	if slices.Contains([]string{"formal_parameter", "spread_parameter", "parameter", "implicit_parameter",
		"catch_formal_parameter", "catch_declaration", "resource"}, kind) {
		return s.bindParameter(node, kind, &fields.name, typ, scope, owner, options)
	}
	if slices.Contains([]string{"declaration_expression", "declaration_pattern", "type_pattern", "record_pattern",
		"var_pattern", "recursive_pattern", "list_pattern", "instanceof_expression"}, kind) {
		if s.lang == Java {
			switch kind {
			case "instanceof_expression", "type_pattern", "record_pattern":
				s.noteJavaPattern(node, kind, owner)
				return options
			}
		}
		s.bindPattern(node, kind, name, scope, owner)
		return options
	}
	switch kind {
	case "local_variable_declaration", "local_declaration_statement", "variable_declaration":
		return s.localDeclarationOptions(node, kind, parent, typ, owner, options)
	case "variable_declarator":
		return s.bindLocal(node, name, scope, owner, options)
	case "enhanced_for_statement", "foreach_statement":
		if owner != nil && s.syntax.kind(name) != "identifier" {
			s.unsupportedBinding(scope, owner)
		}
	}
	return options
}

func (s *managedScanner[N]) localDeclarationOptions(
	node N, kind, parent string, typ N, owner *managedCallable, options managedWalk,
) managedWalk {
	options.isLocal = options.isLocal || owner != nil &&
		(kind != "variable_declaration" || parent == "for_statement" ||
			parent == "using_statement" || parent == "fixed_statement")
	options.implicitRead = options.implicitRead || s.syntaxHas(node, "using") ||
		parent == "using_statement" || parent == "fixed_statement"
	if s.syntax.kind(typ) != "" {
		options.boolean = s.boolType(typ, node)
		options.addressSensitive = s.syntax.kind(typ) == "ref_type" || s.text(typ) == "dynamic"
	}
	return options
}

func (s *managedScanner[N]) bindLocal(
	node, name N, scope *managedScope, owner *managedCallable, options managedWalk,
) managedWalk {
	if options.isLocal && owner != nil {
		if s.syntax.kind(name) != "identifier" {
			s.unsupportedBinding(scope, owner)
		} else {
			options.boolean = options.boolean && s.syntax.kind(s.syntax.field(node, "dimensions")) == ""
			s.bind(scope, name, owner, options, false)
		}
	}
	return options
}

func (s *managedScanner[N]) bindParameter(
	node N, kind string, name *N, typ N,
	scope *managedScope, owner *managedCallable, options managedWalk,
) managedWalk {
	if owner != nil {
		options.boolean = kind != "spread_parameter" && s.boolType(typ, node)
		options.isLocal = false
		options.addressSensitive = s.syntax.kind(typ) == "ref_type" || s.text(typ) == "dynamic"
		for child := range s.syntax.named(node) {
			if s.syntax.kind(child) == "modifier" && slices.Contains([]string{"ref", "in", "out"}, s.text(child)) {
				options.addressSensitive = true
			}
		}
		if kind == "implicit_parameter" && s.syntax.kind(*name) == "" {
			for child := range s.syntax.named(node) {
				if s.syntax.kind(child) == "identifier" {
					*name = child
					break
				}
			}
		}
		s.bind(scope, *name, owner, options, false)
	}
	return options
}

func (s *managedScanner[N]) bindPattern(node N, kind string, name N, scope *managedScope, owner *managedCallable) {
	if owner != nil && (kind != "instanceof_expression" || s.syntax.kind(name) != "" ||
		s.syntax.kind(s.syntax.field(node, "pattern")) != "") {
		if s.syntax.kind(name) == "identifier" {
			s.bind(scope, name, owner, managedWalk{}, true)
		}
		s.unsupportedBinding(scope, owner)
	}
}

type managedChildExits struct {
	exit, thenExit, elseExit, tryExit, catchExit, finallyExit managedControl
	hasCatch                                                  bool
}

func (s *managedScanner[N]) walkChildren(
	node N, kind string, fields managedNodeFields[N],
	scope *managedScope, owner *managedCallable, options managedWalk, depth int,
) managedControl {
	sequence := managedControlBlock(kind)
	var flow managedChildExits
	var unreachableKey, branchSite string
	if kind == "if_statement" && owner != nil {
		branchSite = s.fingerprint(fields.condition)
	}
	for child := range s.syntax.named(node) {
		childKind := s.syntax.kind(child)
		if childKind == "comment" || javaComment(childKind) {
			continue
		}
		childOptions := s.childOptions(node, child, kind, branchSite, fields, scope, owner, options)
		childScope := scope
		if s.lang == Java {
			childOptions.javaScopeAfterIf = sequence
			if kind == "object_creation_expression" && childKind == "class_body" {
				switch s.text(fields.typ) {
				case "java.lang.Runnable", "java.lang.Object":
				default:
					childOptions.javaCaptureUncertain = true
				}
			}
			childScope = s.javaPatternChildScope(node, child, kind, fields, scope, owner)
		}
		if sequence && flow.exit != managedContinues && owner != nil && childKind != "switch_label" {
			owner.flow = append(owner.flow, managedPendingFact{UnreachableCode, s.syntax.span(child), scope.key + unreachableKey + s.fingerprint(child), "No execution path reaches this statement after the preceding exit"})
		}
		childExit := s.walk(child, kind, childScope, owner, childOptions, depth+1)
		if sequence && flow.exit == managedContinues && childExit != managedContinues {
			flow.exit, unreachableKey = childExit, s.fingerprint(child)
		}
		s.observeChildExit(&flow, kind, childKind, child, childExit, fields)
	}
	return s.completeFlow(node, kind, fields, scope, owner, options, flow)
}

func (s *managedScanner[N]) childOptions(
	node, child N, kind, branchSite string, fields managedNodeFields[N],
	scope *managedScope, owner *managedCallable, options managedWalk,
) managedWalk {
	name, typ, body := fields.name, fields.typ, fields.body
	alternative, consequence := fields.alternative, fields.consequence
	childOptions := options
	childOptions.branchContext = s.childBranchContext(
		child, alternative, consequence, options.branchContext, branchSite,
	)
	childOptions.noValueUse = options.noValueUse || s.skipValueUse(node, child, kind, name, typ)
	childOptions.isParameter = kind == "inferred_parameters"
	if slices.Contains([]string{
		"catch_clause", "finally_clause", "try_statement", "try_with_resources_statement",
	}, kind) {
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
	if (kind == "foreach_statement" || kind == "enhanced_for_statement") &&
		s.same(child, body) && owner != nil && s.syntax.kind(name) == "identifier" {
		s.bind(scope, name, owner, managedWalk{
			isLocal: true, boolean: s.boolType(typ, node), branchContext: options.branchContext,
		}, false)
	}
	return childOptions
}

func (s *managedScanner[N]) childBranchContext(
	child, alternative, consequence N, parentContext, branchSite string,
) string {
	if branchSite == "" {
		return parentContext
	}
	role := ""
	if s.same(child, consequence) {
		role = "then"
	} else if s.same(child, alternative) {
		role = "else"
	}
	if role == "" {
		return parentContext
	}
	key := sha256.Sum256([]byte(parentContext + ":" + branchSite + ":" + role))
	return hex.EncodeToString(key[:])
}

func (s *managedScanner[N]) observeChildExit(
	flow *managedChildExits, kind, childKind string, child N,
	childExit managedControl, fields managedNodeFields[N],
) {
	alternative, consequence, body := fields.alternative, fields.consequence, fields.body
	switch kind {
	case "if_statement":
		if s.same(child, consequence) {
			flow.thenExit = childExit
		}
		if s.same(child, alternative) {
			flow.elseExit = childExit
		}
	case "try_statement", "try_with_resources_statement":
		if s.same(child, body) {
			flow.tryExit = childExit
		}
		if childKind == "catch_clause" {
			if !flow.hasCatch {
				flow.catchExit = childExit
			} else {
				flow.catchExit = managedMergeExits(flow.catchExit, childExit)
			}
			flow.hasCatch = true
		}
		if childKind == "finally_clause" {
			flow.finallyExit = childExit
		}
	case "catch_clause", "finally_clause", "synchronized_statement", "lock_statement",
		"using_statement", "checked_statement":
		if childKind == "block" || s.same(child, body) {
			flow.exit = childExit
		}
	}
}

func (s *managedScanner[N]) completeFlow(
	node N, kind string, fields managedNodeFields[N],
	scope *managedScope, owner *managedCallable, options managedWalk, flow managedChildExits,
) managedControl {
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
		return s.completeConditionalFlow(node, fields, scope, owner, options, flow)
	case "try_statement", "try_with_resources_statement":
		if flow.finallyExit != managedContinues {
			return flow.finallyExit
		}
		if flow.hasCatch {
			return managedMergeExits(flow.tryExit, flow.catchExit)
		}
		return flow.tryExit
	case "switch_section", "switch_block_statement_group":
		return managedContinues
	}
	return flow.exit
}

func (s *managedScanner[N]) completeConditionalFlow(
	node N, fields managedNodeFields[N], scope *managedScope, owner *managedCallable,
	options managedWalk, flow managedChildExits) managedControl {
	alternative, consequence, condition := fields.alternative, fields.consequence, fields.condition
	if s.lang == Java && options.javaScopeAfterIf && owner != nil {
		if flow.thenExit == managedContinues && flow.elseExit != managedContinues {
			s.bindJavaPatterns(scope, owner, s.javaPatternsWhen(condition, true, 0))
		} else if flow.elseExit == managedContinues && flow.thenExit != managedContinues {
			s.bindJavaPatterns(scope, owner, s.javaPatternsWhen(condition, false, 0))
		}
	}
	if owner != nil && s.syntax.kind(alternative) == "block" && s.syntax.kind(consequence) == "block" &&
		(flow.thenExit == managedExitsFunction || flow.thenExit == managedThrows && !options.conditional) {
		for child := range s.syntax.children(node) {
			if s.syntax.kind(child) == "else" {
				owner.flow = append(owner.flow, managedPendingFact{
					UnnecessaryElse, s.syntax.span(child), scope.key + s.fingerprint(condition),
					"The preceding branch always exits; the following block can keep its own scope without else",
				})
				break
			}
		}
	}
	return managedMergeExits(flow.thenExit, flow.elseExit)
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
	case "method_reference":
		for receiver := range s.syntax.named(node) {
			if !javaComment(s.syntax.kind(receiver)) {
				return !s.same(child, receiver)
			}
		}
	case "type_pattern", "record_pattern_component":
		return s.lang == Java && s.syntax.kind(child) == "identifier"
	case "lambda_expression":
		return s.syntax.kind(child) == "identifier" && s.same(child, s.syntax.field(node, "parameters"))
	}
	return false
}
