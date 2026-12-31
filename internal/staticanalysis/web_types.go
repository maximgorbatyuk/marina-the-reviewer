package staticanalysis

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/xo/transit"
)

type webTypeCollector struct {
	ctx           context.Context
	source        []byte
	typed, module bool
	parts         []typePart
	aliases       map[string]string
	blocks        map[string]int
}

type webTypePath struct {
	qualifier string
	scope     *webTypeScope
	part      int
}

type webTypeScope struct {
	parent   *webTypeScope
	bindings map[string]webTypeBinding
	values   map[string]bool
}

type webTypeBinding struct {
	target    string
	alias     transit.Node
	parameter bool
	nominal   bool
}

func (s *webTypeScope) lookup(name string) (webTypeBinding, *webTypeScope) {
	for depth := 0; s != nil && depth < maxTreeDepth; s, depth = s.parent, depth+1 {
		if binding, exists := s.bindings[name]; exists {
			return binding, s
		}
	}
	return webTypeBinding{}, nil
}

func (s *webTypeScope) shadowsValue(name string) bool {
	for depth := 0; s != nil && depth < maxTreeDepth; s, depth = s.parent, depth+1 {
		if shadowed, exists := s.values[name]; exists {
			return shadowed
		}
	}
	return false
}

func (m *webTypeCollector) enter(node, parent transit.Node, path webTypePath) webTypePath {
	switch node.Kind() {
	case "internal_module", "module":
		name, _ := node.ChildByFieldName("name")
		path.qualifier = webTypeQualifiedName(path.qualifier, webTypeName(m.source, name))
	case "program", "statement_block", "switch_case", "switch_default":
		if parent != (transit.Node{}) && !webFunction(parent.Kind()) &&
			parent.Kind() != "internal_module" && parent.Kind() != "module" {
			if m.blocks == nil {
				m.blocks = make(map[string]int)
			}
			m.blocks[path.qualifier]++
			path.qualifier = webTypeQualifiedName(path.qualifier, "@block"+strconv.Itoa(m.blocks[path.qualifier]))
		}
		path.scope = m.scope(node, path)
	}
	if webFunction(node.Kind()) {
		if name := webDeclaredName(m.source, node, parent); name != "" {
			path.qualifier = webTypeQualifiedName(path.qualifier, name)
		}
		scope := &webTypeScope{parent: path.scope, values: make(map[string]bool)}
		if parameters, ok := node.ChildByFieldName("parameters"); ok {
			for parameter := range parameters.NamedChildren() {
				webBoundNames(m.ctx, m.source, parameter, func(name string) { scope.values[name] = true })
			}
		} else if parameter, ok := node.ChildByFieldName("parameter"); ok {
			webBoundNames(m.ctx, m.source, parameter, func(name string) { scope.values[name] = true })
		}
		path.scope = scope
	}
	if _, declared := webTypeBody(node); declared {
		name := webDeclaredName(m.source, node, parent)
		if name == "" {
			name = "@class"
		}
		path.qualifier = webTypeQualifiedName(path.qualifier, webIdentifierText(name))
		m.parts = append(m.parts, typePart{
			name: path.qualifier, start: node.StartByte(), end: node.EndByte(),
			partial: node.Kind() == "interface_declaration",
		})
		path.part = len(m.parts)
	}
	if parameters, ok := node.ChildByFieldName("type_parameters"); ok {
		scope := &webTypeScope{parent: path.scope, bindings: make(map[string]webTypeBinding)}
		for parameter := range parameters.NamedChildren() {
			if name, ok := parameter.ChildByFieldName("name"); ok {
				scope.bindings[webTypeName(m.source, name)] = webTypeBinding{parameter: true}
			}
		}
		path.scope = scope
	}
	if path.part != 0 {
		if body, declared := webTypeBody(node); declared {
			m.members(&m.parts[path.part-1], body, path.scope)
		}
		m.recordReference(&m.parts[path.part-1], node, parent, path.scope)
	}
	return path
}

func webTypeBody(node transit.Node) (transit.Node, bool) {
	switch node.Kind() {
	case "class", "class_declaration", "abstract_class_declaration", "interface_declaration", "enum_declaration":
		return node.ChildByFieldName("body")
	case "type_alias_declaration":
		body, ok := node.ChildByFieldName("value")
		return body, ok && body.Kind() == "object_type"
	}
	return transit.Node{}, false
}

func (m *webTypeCollector) scope(node transit.Node, path webTypePath) *webTypeScope {
	scope := &webTypeScope{parent: path.scope, bindings: make(map[string]webTypeBinding), values: make(map[string]bool)}
	for child := range node.NamedChildren() {
		if m.ctx.Err() != nil {
			break
		}
		if child.Kind() == "import_statement" {
			m.module = m.module || node.Kind() == "program"
			m.imports(child, scope)
			continue
		}
		export := child.Kind() == "export_statement"
		defaultExport := export && webHasDirectChild(child, "default")
		if export {
			m.module = m.module || node.Kind() == "program"
			if path.qualifier == "" {
				m.recordExportClause(child)
				if value, ok := child.ChildByFieldName("value"); defaultExport && ok {
					switch value.Kind() {
					case "class":
						m.recordExport("default", webDeclaredName(m.source, value, child), true)
					case "identifier":
						m.recordExport("default", webTypeName(m.source, value), true)
					}
				}
			}
			child, _ = child.ChildByFieldName("declaration")
		}
		if child == (transit.Node{}) {
			continue
		}
		if child.Kind() == "ambient_declaration" {
			for declaration := range child.NamedChildren() {
				if !webTrivia(declaration.Kind()) {
					child = declaration
					break
				}
			}
		}
		switch child.Kind() {
		case "type_alias_declaration", "interface_declaration", "class_declaration", "abstract_class_declaration", "enum_declaration":
			name, _ := child.ChildByFieldName("name")
			local := webTypeName(m.source, name)
			if local == "" {
				continue
			}
			target := webTypeQualifiedName(path.qualifier, local)
			binding := webTypeBinding{target: target, nominal: true}
			if child.Kind() == "type_alias_declaration" {
				value, _ := child.ChildByFieldName("value")
				binding.nominal = value.Kind() == "object_type"
				if _, generic := child.ChildByFieldName("type_parameters"); !generic {
					binding.alias = value
				}
				if reference := m.simpleAlias(binding.alias); reference != "" {
					m.aliases[target] = reference
				}
			}
			if child.Kind() != "type_alias_declaration" && child.Kind() != "interface_declaration" {
				scope.values[local] = false
			}
			scope.bindings[local] = binding
			m.aliases["local:"+target] = target
			if export && path.qualifier == "" {
				m.recordExport(local, target, defaultExport)
			}
		case "lexical_declaration", "variable_declaration":
			for declarator := range child.NamedChildren() {
				if declarator.Kind() != "variable_declarator" {
					continue
				}
				name, _ := declarator.ChildByFieldName("name")
				webBoundNames(m.ctx, m.source, name, func(binding string) { scope.values[binding] = true })
				value, ok := declarator.ChildByFieldName("value")
				if ok && value.Kind() == "class" && name.Kind() == "identifier" {
					local := webTypeName(m.source, name)
					target := webTypeQualifiedName(path.qualifier, local)
					scope.bindings[local], scope.values[local] = webTypeBinding{target: target, nominal: true}, false
					if export && path.qualifier == "" {
						m.recordExport(local, target, defaultExport)
					}
				}
			}
		}
	}
	return scope
}

func (m *webTypeCollector) simpleAlias(node transit.Node) string {
	for node != (transit.Node{}) {
		switch node.Kind() {
		case "parenthesized_type":
			node, _ = webFirstTypeChild(node)
		case "type_identifier", "nested_type_identifier", "predefined_type":
			return webTypeName(m.source, node)
		default:
			return ""
		}
	}
	return ""
}

func (m *webTypeCollector) recordExport(local, target string, defaultExport bool) {
	if defaultExport {
		local = "default"
	}
	m.aliases["export:"+local] = target
}

func (m *webTypeCollector) recordExportClause(node transit.Node) {
	source, hasSource := node.ChildByFieldName("source")
	module := m.moduleName(source)
	for clause := range node.NamedChildren() {
		if clause.Kind() != "export_clause" {
			continue
		}
		for specifier := range clause.NamedChildren() {
			nameNode, _ := specifier.ChildByFieldName("name")
			name := webTypeName(m.source, nameNode)
			if name == "" || hasSource && module == "" {
				continue
			}
			exported := name
			if alias, exists := specifier.ChildByFieldName("alias"); exists {
				exported = webTypeName(m.source, alias)
			}
			target := name
			if hasSource {
				target = module + "#" + name
			}
			m.recordExport(exported, target, false)
		}
	}
}

func (m *webTypeCollector) imports(node transit.Node, scope *webTypeScope) {
	source, ok := node.ChildByFieldName("source")
	if !ok {
		return
	}
	module := m.moduleName(source)
	for clause := range node.NamedChildren() {
		if clause.Kind() != "import_clause" {
			continue
		}
		for child := range clause.NamedChildren() {
			switch child.Kind() {
			case "identifier":
				m.recordImport(scope, webTypeName(m.source, child), module, "default")
			case "namespace_import":
				name, _ := webFirstTypeChild(child)
				m.recordImport(scope, webTypeName(m.source, name), module, "")
			case "named_imports":
				for specifier := range child.NamedChildren() {
					name, _ := specifier.ChildByFieldName("name")
					external := webTypeName(m.source, name)
					local := external
					if alias, exists := specifier.ChildByFieldName("alias"); exists {
						local = webTypeName(m.source, alias)
					}
					m.recordImport(scope, local, module, external)
				}
			}
		}
	}
}

func (m *webTypeCollector) recordImport(scope *webTypeScope, local, module, name string) {
	if local == "" {
		return
	}
	scope.values[local] = false
	if module == "" {
		scope.bindings[local] = webTypeBinding{}
		return
	}
	target := module + "#" + name
	scope.bindings[local] = webTypeBinding{target: target}
	m.aliases[local] = target
}

func (m *webTypeCollector) moduleName(node transit.Node) string {
	fragment, ok := webFirstTypeChild(node)
	if !ok || fragment.Kind() != "string_fragment" || node.NamedChildCount() != 1 {
		return ""
	}
	return webNameText(m.source, fragment)
}

func webFirstTypeChild(node transit.Node) (transit.Node, bool) {
	if node != (transit.Node{}) {
		for child := range node.NamedChildren() {
			if !webTrivia(child.Kind()) {
				return child, true
			}
		}
	}
	return transit.Node{}, false
}

func webTypeName(source []byte, node transit.Node) string {
	if node == (transit.Node{}) {
		return ""
	}
	switch node.Kind() {
	case "identifier", "type_identifier", "property_identifier", "private_property_identifier", "predefined_type", "nested_type_identifier", "nested_identifier", "member_expression":
		if node.Kind() == "nested_type_identifier" || node.Kind() == "nested_identifier" || node.Kind() == "member_expression" {
			left, ok := node.ChildByFieldName("object")
			right, _ := node.ChildByFieldName("property")
			if !ok {
				left, _ = node.ChildByFieldName("module")
				right, _ = node.ChildByFieldName("name")
			}
			prefix, local := webTypeName(source, left), webTypeName(source, right)
			if prefix != "" && local != "" {
				return webQualifiedName(prefix, local)
			}
			return ""
		}
		return webIdentifierText(webNameText(source, node))
	case "string":
		fragment, ok := webFirstTypeChild(node)
		if ok && fragment.Kind() == "string_fragment" && node.NamedChildCount() == 1 {
			return webNameText(source, fragment)
		}
	}
	return ""
}

func webTypeQualifiedName(parent, name string) string {
	// The import separator also needs to stay out of names for local declaration scopes.
	qualified := webQualifiedName(parent, strings.ReplaceAll(name, "#", "@"))
	if hash, hashed := strings.CutPrefix(qualified, "#"); hashed {
		return "@" + hash
	}
	return qualified
}

func webTypeLimited(part *typePart, rule RuleID, reason string) {
	if part.reasons == nil {
		part.reasons = make(map[RuleID]string)
	}
	part.reasons[rule] = reason
}

func (m *webTypeCollector) members(part *typePart, body transit.Node, scope *webTypeScope) {
	type method struct{ ownerKey, signature string }
	var definitions []method
	overloads := make(map[string]bool)
	for child := range body.NamedChildren() {
		if m.ctx.Err() != nil {
			return
		}
		switch child.Kind() {
		case "field_definition", "public_field_definition", "property_signature":
			part.fields++
			annotation, typed := child.ChildByFieldName("type")
			if typed {
				m.dependency(part, annotation, scope)
				continue
			}
			if documented := m.fieldDocType(child); documented != "" {
				m.namedDependency(part, documented, scope)
				m.namedReference(part, documented, scope)
				continue
			}
			value, _ := child.ChildByFieldName("value")
			if !m.provenPrimitiveInitializer(value) && (value == (transit.Node{}) || value.Kind() != "new_expression") {
				webTypeLimited(part, MaxDependenciesPerType, "web_field_type_unresolved")
			}
		case "method_definition", "method_signature", "abstract_method_signature":
			name, _ := child.ChildByFieldName("name")
			if webTypeName(m.source, name) == "constructor" && body.Kind() == "class_body" && !webHasDirectChild(child, "static") {
				m.constructor(part, child, scope)
				continue
			}
			methodName := webTypeName(m.source, name)
			if methodName == "" && name != (transit.Node{}) {
				methodName = webNameText(m.source, name)
			}
			for _, modifier := range []string{"static", "get", "set"} {
				if webHasDirectChild(child, modifier) {
					methodName = modifier + " " + methodName
				}
			}
			_, signature := webFunctionParameters(m.ctx, m.source, child, body)
			key := methodName + ":" + signature
			if child.Kind() == "method_definition" {
				definitions = append(definitions, method{methodName, key})
			} else {
				part.methods = append(part.methods, key)
				overloads[methodName] = true
			}
		}
	}
	for _, definition := range definitions {
		if !overloads[definition.ownerKey] {
			part.methods = append(part.methods, definition.signature)
		}
	}
}

func (m *webTypeCollector) constructor(part *typePart, node transit.Node, scope *webTypeScope) {
	parameters, _ := node.ChildByFieldName("parameters")
	if parameters == (transit.Node{}) {
		return
	}
	docs := m.parameterDocTypes(node)
	for parameter := range parameters.NamedChildren() {
		if m.ctx.Err() != nil {
			return
		}
		if webTrivia(parameter.Kind()) {
			continue
		}
		if webHasDirectChild(parameter, "accessibility_modifier") || webHasDirectChild(parameter, "readonly") {
			if node.Kind() == "method_definition" {
				part.fields++
			}
		}
		if annotation, exists := parameter.ChildByFieldName("type"); exists {
			m.dependency(part, annotation, scope)
		} else if declared := docs[webParameterName(m.source, parameter)]; declared != "" {
			m.namedDependency(part, declared, scope)
			m.namedReference(part, declared, scope)
		} else {
			webTypeLimited(part, MaxDependenciesPerType, "web_constructor_parameter_type_unresolved")
		}
	}
}

func (m *webTypeCollector) dependency(part *typePart, node transit.Node, scope *webTypeScope) {
	if m.ctx.Err() != nil {
		return
	}
	switch node.Kind() {
	case "type_annotation", "array_type", "parenthesized_type", "readonly_type", "union_type", "intersection_type", "optional_type", "rest_type", "tuple_type":
		for child := range node.NamedChildren() {
			if !webTrivia(child.Kind()) {
				m.dependency(part, child, scope)
			}
		}
	case "generic_type":
		if name, exists := node.ChildByFieldName("name"); exists {
			m.namedDependency(part, webTypeName(m.source, name), scope)
		}
	case "type_identifier", "nested_type_identifier", "predefined_type":
		m.namedDependency(part, webTypeName(m.source, node), scope)
	case "literal_type", "function_type":
	default:
		webTypeLimited(part, MaxDependenciesPerType, "web_dependency_type_unresolved")
	}
}

func (m *webTypeCollector) namedDependency(part *typePart, name string, scope *webTypeScope) {
	if name == "" || name == "unknown" || name == "any" {
		webTypeLimited(part, MaxDependenciesPerType, "web_dependency_type_unresolved")
		return
	}
	if target := m.resolveTypeName(name, scope, 0); target != "" && !webIntrinsicType(target) {
		part.dependencies = append(part.dependencies, target)
	}
}

func webIntrinsicType(name string) bool {
	return slices.Contains([]string{"boolean", "number", "bigint", "string", "symbol", "null", "undefined", "void", "never", "unknown", "any", "object"}, name)
}

func (m *webTypeCollector) provenPrimitiveInitializer(node transit.Node) bool {
	if node == (transit.Node{}) {
		return false
	}
	switch node.Kind() {
	case "true", "false", "number", "string", "null":
		return true
	case "template_string":
		return !webHasDirectChild(node, "template_substitution")
	}
	return false
}

func (m *webTypeCollector) recordReference(part *typePart, node, parent transit.Node, scope *webTypeScope) {
	var name string
	switch node.Kind() {
	case "type_identifier", "nested_type_identifier":
		switch parent.Kind() {
		case "nested_type_identifier", "nested_identifier", "type_parameter", "infer_type", "class", "class_declaration", "abstract_class_declaration", "interface_declaration", "type_alias_declaration", "enum_declaration":
			if declared, exists := parent.ChildByFieldName("name"); exists && declared.Equal(node) ||
				parent.Kind() == "nested_type_identifier" || parent.Kind() == "nested_identifier" || parent.Kind() == "infer_type" {
				return
			}
		}
		name = webTypeName(m.source, node)
	case "predefined_type":
		name = webTypeName(m.source, node)
		switch name {
		case "void", "never", "unknown", "any":
			return
		}
	case "new_expression", "extends_clause", "class_heritage":
		switch node.Kind() {
		case "new_expression":
			constructor, _ := node.ChildByFieldName("constructor")
			name = webTypeName(m.source, constructor)
		case "extends_clause":
			parent, _ := node.ChildByFieldName("value")
			name = webTypeName(m.source, parent)
		case "class_heritage":
			if m.typed {
				return
			}
			parent, _ := webFirstTypeChild(node)
			name = webTypeName(m.source, parent)
		}
		first, _, _ := strings.Cut(name, ".")
		if name == "" || scope.shadowsValue(first) {
			webTypeLimited(part, MaxReferencedTypes, "web_constructor_type_unresolved")
			return
		}
	case "type_query":
		value, _ := webFirstTypeChild(node)
		name = webTypeName(m.source, value)
		first, _, _ := strings.Cut(name, ".")
		if binding, _ := scope.lookup(first); binding.target == "" || scope.shadowsValue(first) {
			return
		}
	default:
		return
	}
	m.namedReference(part, name, scope)
}

func (m *webTypeCollector) namedReference(part *typePart, name string, scope *webTypeScope) {
	if target := m.resolveTypeName(name, scope, 0); target != "" && target != part.name {
		part.references = append(part.references, target)
	}
}

func (m *webTypeCollector) resolveTypeName(name string, scope *webTypeScope, depth int) string {
	if depth == 32 {
		return name
	}
	first, rest, qualified := strings.Cut(name, ".")
	binding, owner := scope.lookup(first)
	if owner == nil {
		return name
	}
	if binding.parameter {
		return ""
	}
	if qualified {
		if target, namespace := strings.CutSuffix(binding.target, "#"); namespace {
			return target + "#" + rest
		}
		if binding.nominal {
			return webTypeQualifiedName(binding.target, rest)
		}
		return name
	}
	if alias := m.simpleAlias(binding.alias); alias != "" {
		return m.resolveTypeName(alias, owner, depth+1)
	}
	if binding.target != "" {
		return binding.target
	}
	return name
}
