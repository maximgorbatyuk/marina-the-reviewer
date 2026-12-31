package staticanalysis

import (
	"context"
	"strings"
	"unicode"

	"github.com/xo/transit"
)

type webBinding struct {
	name        string
	context     string
	declaration transit.Node
	initializer transit.Node
	scope       *webValueScope
	rule        RuleID
	fileVar     bool
	mutable     bool
	used        bool
	ambiguous   bool
	implicitJSX bool
}

type webValueScope struct {
	parent   *webValueScope
	values   map[string]*webBinding
	types    map[string]*webBinding
	callable int
	varScope bool
	dynamic  bool
}

func (s *webValueScope) resolve(name string, typeName bool) *webBinding {
	for ; s != nil; s = s.parent {
		bindings := s.values
		if typeName {
			bindings = s.types
		}
		if binding := bindings[name]; binding != nil {
			return binding
		}
	}
	return nil
}

type webSemanticCollector struct {
	ctx          context.Context
	source       []byte
	boundaries   map[transit.Node]*webValueScope
	declarations map[transit.Node]bool
	bindings     []*webBinding
	evidence     map[int]*semanticEvidence
	completions  map[transit.Node]webCompletion
	guardKeys    map[transit.Node]string
	remaining    int
	jsx          bool
	jsxRuntime   jsxRuntime
	jsxFactories []string
	jsxNames     map[int]bool
	module       bool
	duplicates   *webDuplicateCollector
	callbacks    map[int]string
}

const webFileEvidence = -1

func collectWebSemanticEvidence(ctx context.Context, source []byte, root transit.Node, duplicates *webDuplicateCollector, style *styleEvidence, callbacks map[int]string, runtime jsxRuntime) map[int]*semanticEvidence {
	m := webSemanticCollector{
		ctx: ctx, source: source, remaining: maxTreeNodes * 4,
		boundaries: make(map[transit.Node]*webValueScope), declarations: make(map[transit.Node]bool),
		evidence: make(map[int]*semanticEvidence), completions: make(map[transit.Node]webCompletion),
		callbacks: callbacks, jsxRuntime: runtime,
	}
	if len(duplicates.requireSources) > 0 {
		m.duplicates = duplicates
	}
	var pragmaRuntime jsxRuntime
	for child := range root.NamedChildren() {
		if !webTrivia(child.Kind()) {
			break
		}
		if child.Kind() == "comment" {
			words := strings.FieldsFunc(child.Text(source), func(r rune) bool { return unicode.IsSpace(r) || r == '*' || r == '/' })
			for i, word := range words {
				if !m.consume() {
					break
				}
				if (word == "@jsx" || word == "@jsxFrag") && i+1 < len(words) {
					name, _, _ := strings.Cut(words[i+1], ".")
					if name != "" {
						m.jsxFactories = append(m.jsxFactories, name)
					}
				}
				if word == "@jsxRuntime" && i+1 < len(words) {
					next := parseJSXRuntime(words[i+1])
					if next == jsxUnknown || pragmaRuntime != jsxUnknown && pragmaRuntime != next {
						pragmaRuntime = jsxConflicting
					} else {
						pragmaRuntime = next
					}
				}
			}
		}
	}
	if pragmaRuntime != jsxUnknown {
		m.jsxRuntime = pragmaRuntime
	}
	if len(m.jsxFactories) != 0 {
		if m.jsxRuntime == jsxAutomatic {
			m.jsxRuntime = jsxConflicting
		}
	} else if m.jsxRuntime == jsxClassic {
		m.jsxFactories = []string{"React"}
	}
	for child := range root.NamedChildren() {
		if child.Kind() == "import_statement" || child.Kind() == "export_statement" {
			m.module = true
			break
		}
	}
	outer := &webValueScope{callable: webFileEvidence, varScope: true}
	m.collectDeclarations(root, transit.Node{}, outer, "")
	if m.remaining > 0 && ctx.Err() == nil {
		if m.duplicates != nil && !m.duplicates.commonJS {
			m.duplicates.commonJS = m.webCommonJS(root, outer)
		}
		m.visit(root, transit.Node{}, outer, webVisit{})
	}
	if m.remaining > 0 && ctx.Err() == nil {
		m.recordUnused()
		duplicates.jestProxyGlobals = !outer.dynamic && outer.resolve("jest", false) == nil && outer.resolve("Proxy", false) == nil
		for i := range style.names {
			if m.jsxNames[style.names[i].span.start] {
				style.names[i].kind = styleTypeName
			}
		}
		return m.evidence
	}
	// An incomplete walk cannot prove that an apparent absence of reads is real.
	if m.duplicates != nil {
		m.duplicates.loaderUnproved = true
	}
	m.evidence = make(map[int]*semanticEvidence)
	clear(m.callbacks)
	for _, rule := range []RuleID{UnreachableCode, SelfAssignment, UnusedVariable, UnusedImport, RedundantBooleanComparison, UnnecessaryElse} {
		m.at(webFileEvidence).limitRule(rule, "web_semantic_budget")
	}
	return m.evidence
}

func (m *webSemanticCollector) consume() bool {
	if m.remaining <= 0 || m.ctx.Err() != nil {
		return false
	}
	m.remaining--
	return true
}

func (m *webSemanticCollector) at(owner int) *semanticEvidence {
	if m.evidence[owner] == nil {
		m.evidence[owner] = &semanticEvidence{}
	}
	return m.evidence[owner]
}

func (m *webSemanticCollector) collectDeclarations(node, parent transit.Node, scope *webValueScope, context string) {
	if !m.consume() || webTrivia(node.Kind()) {
		return
	}
	kind := node.Kind()
	if webFunction(kind) {
		m.collectCallable(node, scope, context)
		return
	}
	switch kind {
	case "statement_block", "switch_body", "for_statement", "for_in_statement", "catch_clause", "internal_module", "module":
		if kind == "internal_module" || kind == "module" {
			m.declareName(scope, node, true, true)
		}
		scope = &webValueScope{parent: scope, callable: scope.callable}
		m.boundaries[node] = scope
	case "class_declaration", "abstract_class_declaration", "class":
		if kind != "class" {
			m.declareName(scope, node, true, true)
		}
		scope = &webValueScope{parent: scope, callable: scope.callable}
		m.boundaries[node] = scope
		if kind == "class" {
			m.declareName(scope, node, true, true)
		}
	case "interface_declaration", "type_alias_declaration":
		m.declareName(scope, node, false, true)
		scope = &webValueScope{parent: scope, callable: scope.callable}
		m.boundaries[node] = scope
	case "enum_declaration":
		m.declareName(scope, node, true, true)
	}
	m.declareGenerics(scope, node)
	switch kind {
	case "variable_declarator":
		pattern, _ := node.ChildByFieldName("name")
		initializer, _ := node.ChildByFieldName("value")
		target := scope
		varDeclaration := parent.Kind() == "variable_declaration"
		if varDeclaration {
			target = webVarScope(scope)
		}
		m.localPattern(target, pattern, initializer, !webHasDirectChild(parent, "const"), varDeclaration, context)
	case "for_in_statement":
		if declaration, hasDeclaration := node.ChildByFieldName("kind"); hasDeclaration {
			pattern, _ := node.ChildByFieldName("left")
			target := scope
			varDeclaration := declaration.Kind() == "var"
			if varDeclaration {
				target = webVarScope(scope)
			}
			m.localPattern(target, pattern, transit.Node{}, declaration.Kind() != "const", varDeclaration, context)
		}
	case "catch_clause":
		if parameter, ok := node.ChildByFieldName("parameter"); ok {
			m.walkPattern(parameter, func(name transit.Node) {
				m.declare(scope, name, "", true, false, true, transit.Node{})
			})
		}
	case "import_statement", "import_alias":
		m.declareImports(scope, node)
	case "call_expression":
		if target, ok := node.ChildByFieldName("function"); ok && m.identifier(webUnwrapValue(target)) == "eval" {
			webExposeScopes(scope)
		}
	case "with_statement":
		webExposeScopes(scope)
	case "jsx_element", "jsx_self_closing_element", "jsx_fragment":
		m.jsx = true
	}
	for i := 0; i < node.NamedChildCount(); i++ {
		if m.remaining == 0 || m.ctx.Err() != nil {
			break
		}
		child, _ := node.NamedChild(i)
		m.collectDeclarations(child, node, scope, m.childContext(node, node.FieldNameForNamedChild(i), context))
	}
}

func (m *webSemanticCollector) collectCallable(node transit.Node, outer *webValueScope, context string) {
	declared := node.Kind() == "function_declaration" || node.Kind() == "generator_function_declaration"
	if declared {
		m.declareName(outer, node, true, false)
		if !m.module && !outer.varScope {
			// Non-module block functions can introduce an additional binding in the enclosing function.
			m.declareName(webVarScope(outer), node, true, false)
		}
	}
	parameters := &webValueScope{parent: outer, callable: node.StartByte()}
	m.boundaries[node] = parameters
	if node.Kind() == "function_expression" || node.Kind() == "generator_function" {
		m.declareName(parameters, node, true, false)
	}
	m.declareGenerics(parameters, node)
	for _, field := range []string{"parameters", "parameter"} {
		if list, ok := node.ChildByFieldName(field); ok {
			m.walkPattern(list, func(name transit.Node) {
				m.declare(parameters, name, "", true, false, true, transit.Node{})
			})
		}
	}
	body, _ := node.ChildByFieldName("body")
	for child := range node.NamedChildren() {
		if m.remaining == 0 || m.ctx.Err() != nil {
			return
		}
		if child.Equal(body) {
			vars := &webValueScope{parent: parameters, callable: parameters.callable, varScope: true}
			if child.Kind() == "statement_block" {
				m.boundaries[child] = vars
				for statement := range child.NamedChildren() {
					if m.remaining == 0 || m.ctx.Err() != nil {
						break
					}
					m.collectDeclarations(statement, child, vars, "")
				}
			} else {
				m.collectDeclarations(child, node, vars, "")
			}
		} else if child.Kind() == "computed_property_name" {
			m.boundaries[child] = outer
			m.collectDeclarations(child, node, outer, context)
		} else {
			m.collectDeclarations(child, node, parameters, "")
		}
	}
}

func webVarScope(scope *webValueScope) *webValueScope {
	for scope.parent != nil && !scope.varScope {
		scope = scope.parent
	}
	return scope
}

func webExposeScopes(scope *webValueScope) {
	for scope != nil && !scope.dynamic {
		scope.dynamic = true
		scope = scope.parent
	}
}

func (m *webSemanticCollector) localPattern(scope *webValueScope, pattern, initializer transit.Node, mutable, varDeclaration bool, context string) {
	m.walkPattern(pattern, func(name transit.Node) {
		rule := UnusedVariable
		if scope.callable == webFileEvidence || scope.varScope && scope.parent != nil && scope.parent.values[m.identifier(name)] != nil {
			rule = ""
		}
		value := transit.Node{}
		if name.Equal(pattern) {
			value = initializer
		}
		if binding := m.declare(scope, name, rule, true, false, mutable, value); binding != nil {
			binding.context = context
			binding.fileVar = varDeclaration && scope.parent == nil
		}
	})
}

func (m *webSemanticCollector) walkPattern(node transit.Node, visit func(transit.Node)) {
	if node == (transit.Node{}) || !m.consume() {
		return
	}
	var field string
	switch node.Kind() {
	case "identifier", "shorthand_property_identifier_pattern", "undefined":
		visit(node)
	case "formal_parameters", "array_pattern", "object_pattern", "rest_pattern":
		for child := range node.NamedChildren() {
			m.walkPattern(child, visit)
		}
	case "assignment_pattern", "object_assignment_pattern":
		field = "left"
	case "pair_pattern":
		field = "value"
	case "required_parameter", "optional_parameter":
		field = "pattern"
	}
	if field != "" {
		if child, ok := node.ChildByFieldName(field); ok {
			m.walkPattern(child, visit)
		}
	}
}

func (m *webSemanticCollector) declareName(scope *webValueScope, node transit.Node, value, typeName bool) {
	if name, ok := node.ChildByFieldName("name"); ok {
		m.declare(scope, name, "", value, typeName, false, transit.Node{})
	}
}

func (m *webSemanticCollector) declareGenerics(scope *webValueScope, node transit.Node) {
	if list, ok := node.ChildByFieldName("type_parameters"); ok {
		for parameter := range list.NamedChildren() {
			if name, ok := parameter.ChildByFieldName("name"); ok {
				m.declare(scope, name, "", false, true, false, transit.Node{})
			}
		}
	}
}

func (m *webSemanticCollector) declare(scope *webValueScope, node transit.Node, rule RuleID, value, typeName, mutable bool, initializer transit.Node) *webBinding {
	name := m.identifier(node)
	if name == "" {
		return nil
	}
	m.declarations[node] = true
	binding := &webBinding{name: name, declaration: node, initializer: initializer, scope: scope, mutable: mutable, rule: rule}
	if value {
		webBind(&scope.values, binding)
	}
	if typeName {
		webBind(&scope.types, binding)
	}
	if rule != "" {
		m.bindings = append(m.bindings, binding)
	}
	return binding
}

func webBind(bindings *map[string]*webBinding, binding *webBinding) {
	if *bindings == nil {
		*bindings = make(map[string]*webBinding)
	}
	if prior := (*bindings)[binding.name]; prior != nil {
		prior.ambiguous, binding.ambiguous = true, true
	} else {
		(*bindings)[binding.name] = binding
	}
}

func (m *webSemanticCollector) declareImports(scope *webValueScope, node transit.Node) {
	if node.Kind() == "import_alias" {
		if name, ok := node.NamedChild(0); ok {
			m.declare(scope, name, UnusedImport, true, true, false, transit.Node{})
		}
		return
	}
	typeOnly := webHasDirectChild(node, "type")
	for child := range node.NamedChildren() {
		switch child.Kind() {
		case "import_require_clause":
			if name, ok := child.NamedChild(0); ok {
				m.declare(scope, name, UnusedImport, !typeOnly, true, false, transit.Node{})
			}
		case "import_clause":
			for part := range child.NamedChildren() {
				switch part.Kind() {
				case "identifier":
					m.declareImport(scope, node, part, typeOnly, true)
				case "namespace_import":
					if name, ok := part.NamedChild(0); ok {
						m.declareImport(scope, node, name, typeOnly, true)
					}
				case "named_imports":
					for specifier := range part.NamedChildren() {
						if specifier.Kind() != "import_specifier" {
							continue
						}
						name, aliased := specifier.ChildByFieldName("alias")
						if !aliased {
							name, _ = specifier.ChildByFieldName("name")
						}
						m.declareImport(scope, node, name, typeOnly || webHasDirectChild(specifier, "type"), false)
					}
				}
			}
		}
	}
}

func (m *webSemanticCollector) declareImport(scope *webValueScope, node, name transit.Node, typeOnly, wholeModule bool) {
	binding := m.declare(scope, name, UnusedImport, !typeOnly, true, false, transit.Node{})
	if binding == nil || typeOnly {
		return
	}
	module, _ := node.ChildByFieldName("source")
	moduleName := strings.Trim(module.Text(m.source), `"'`)
	binding.implicitJSX = binding.name == "React" || binding.name == "h" ||
		wholeModule && (moduleName == "react" || moduleName == "preact")
}

func (m *webSemanticCollector) recordUnused() {
	for _, binding := range m.bindings {
		if m.ctx.Err() != nil {
			return
		}
		if binding.used {
			continue
		}
		evidence := m.at(binding.scope.callable)
		if binding.scope.dynamic || binding.ambiguous {
			evidence.limitRule(binding.rule, "web_binding_unproven")
			continue
		}
		if m.jsx && binding.implicitJSX && (m.jsxRuntime == jsxUnknown || m.jsxRuntime == jsxConflicting) {
			evidence.limitRule(binding.rule, "web_jsx_runtime_unproven")
			continue
		}
		message := "The local binding has no reads in its scope"
		if binding.rule == UnusedImport {
			message = "The imported binding has no references in the module"
		}
		evidence.record(binding.rule, webBranchSpan(binding.declaration), binding.name+":"+binding.context, message)
	}
}

func (m *webSemanticCollector) identifier(node transit.Node) string {
	if node == (transit.Node{}) {
		return ""
	}
	switch node.Kind() {
	case "identifier", "type_identifier", "shorthand_property_identifier", "shorthand_property_identifier_pattern", "undefined":
		return webIdentifierText(node.Text(m.source))
	}
	return ""
}
