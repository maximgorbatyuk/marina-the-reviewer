package staticanalysis

import (
	"context"
	"path"
	"strings"

	"github.com/xo/transit"
)

const rustPrimitivePrefix = "primitive:"
const maxRustTypeScopeDepth = 128

type rustTypeBinding struct {
	name                           string
	alias                          transit.Node
	declared, parameter, uncertain bool
}

type rustTypeScope struct {
	parent   *rustTypeScope
	module   string
	bindings map[string]rustTypeBinding
	wildcard bool
}

func (s *rustTypeScope) add(name string, binding rustTypeBinding) {
	if name == "" {
		return
	}
	if _, exists := s.bindings[name]; exists {
		binding.uncertain = true
	}
	if s.bindings == nil {
		s.bindings = map[string]rustTypeBinding{}
	}
	s.bindings[name] = binding
}

func (s *rustTypeScope) lookup(name string) (rustTypeBinding, *rustTypeScope) {
	depth := 0
	for scope := s; scope != nil; scope = scope.parent {
		if binding, ok := scope.bindings[name]; ok {
			return binding, scope
		}
		depth++
		if scope.wildcard || depth >= maxRustTypeScopeDepth {
			return rustTypeBinding{uncertain: true}, scope
		}
	}
	return rustTypeBinding{}, nil
}

func rustTypeDeclarations(ctx context.Context, source string, node transit.Node, parent *rustTypeScope, module string, local, inherited bool, aliases map[string]string) *rustTypeScope {
	scope := &rustTypeScope{parent: parent, module: module}
	var customModulePath string
	var hasCustomModulePath bool
	for child, gated := range rustBranchChildren(ctx, source, node, inherited) {
		if child.Kind() == "attribute_item" {
			if attribute := rustFirstNamed(child); attribute != (transit.Node{}) {
				if rustName(source, rustFirstNamed(attribute)) == "path" {
					if hasCustomModulePath {
						customModulePath = ""
					} else {
						customModulePath = rustLiteralModulePath(source, attribute)
					}
					hasCustomModulePath = true
				}
			}
			continue
		}
		if rustComment(child.Kind()) {
			continue
		}
		redirected, literal := hasCustomModulePath, customModulePath
		hasCustomModulePath, customModulePath = false, ""
		name, _ := child.ChildByFieldName("name")
		short := rustName(source, name)
		full := rustQualifiedName(module, short)
		switch child.Kind() {
		case "struct_item", "enum_item", "union_item", "trait_item":
			scope.add(short, rustTypeBinding{name: full, declared: true, uncertain: local || gated})
		case "type_item":
			target, _ := child.ChildByFieldName("type")
			scope.add(short, rustTypeBinding{alias: target, uncertain: gated})
		case "mod_item":
			scope.add(short, rustTypeBinding{name: full, uncertain: gated || local})
			if !local && short != "" {
				kind := "external"
				_, inline := child.ChildByFieldName("body")
				if inline {
					kind = "inline"
				}
				if gated || redirected && (literal == "" || inline || module != "") {
					kind = "conditional"
				} else if redirected {
					kind = "path:" + literal
				}
				aliases["module:"+full] = kind
			}
		case "use_declaration":
			if argument, ok := child.ChildByFieldName("argument"); ok {
				scope.imports(ctx, source, argument, "", gated)
			}
		case "macro_invocation":
			// A macro in item position can add a type to the lexical scope.
			scope.wildcard = true
		}
	}
	if !local {
		for name, binding := range scope.bindings {
			if binding.alias == (transit.Node{}) || binding.uncertain {
				continue
			}
			if target, _ := scope.nominal(ctx, source, binding.alias, 0); target != "" {
				aliases[rustQualifiedName(module, name)] = target
			}
		}
	}
	if local && parent != nil && len(scope.bindings) == 0 && !scope.wildcard {
		return parent
	}
	return scope
}

func rustLiteralModulePath(source string, attribute transit.Node) string {
	value, ok := attribute.ChildByFieldName("value")
	if !ok || value.Kind() != "string_literal" {
		return ""
	}
	quoted := rustNodeText(source, value)
	if len(quoted) < 3 || quoted[0] != '"' || quoted[len(quoted)-1] != '"' {
		return ""
	}
	literal := quoted[1 : len(quoted)-1]
	if strings.ContainsAny(literal, "\\\x00\r\n") || path.IsAbs(literal) || path.Clean(literal) != literal || literal == "." || literal == ".." || strings.HasPrefix(literal, "../") {
		return ""
	}
	return literal
}

func rustInlineTypePath(module, name string) (string, bool) {
	if strings.HasPrefix(name, "crate::") {
		return name, true
	}
	if local, ok := strings.CutPrefix(name, "self::"); ok {
		if module == "" {
			return name, true
		}
		return rustQualifiedName(module, local), true
	}
	if !strings.HasPrefix(name, "super::") {
		return name, false
	}
	for module != "" && strings.HasPrefix(name, "super::") {
		module = rustEnclosing(module)
		name = strings.TrimPrefix(name, "super::")
	}
	if module == "" && !strings.HasPrefix(name, "super::") {
		return "self::" + name, true
	}
	return rustQualifiedName(module, name), true
}

func (s *rustTypeScope) imports(ctx context.Context, source string, node transit.Node, prefix string, gated bool) {
	if ctx.Err() != nil {
		return
	}
	switch node.Kind() {
	case "use_as_clause":
		alias, _ := node.ChildByFieldName("alias")
		pathNode, _ := node.ChildByFieldName("path")
		full, _ := rustInlineTypePath(s.module, rustQualifiedName(prefix, rustTypeText(ctx, source, pathNode)))
		s.add(rustName(source, alias), rustTypeBinding{name: full, uncertain: gated})
	case "scoped_use_list":
		pathNode, _ := node.ChildByFieldName("path")
		list, ok := node.ChildByFieldName("list")
		if ok {
			s.imports(ctx, source, list, rustQualifiedName(prefix, rustTypeText(ctx, source, pathNode)), gated)
		}
	case "use_list":
		for child := range node.NamedChildren() {
			s.imports(ctx, source, child, prefix, gated)
		}
	case "identifier", "scoped_identifier", "self":
		full := rustQualifiedName(prefix, rustTypeText(ctx, source, node))
		if node.Kind() == "self" && prefix != "" {
			full = prefix
		}
		parts := strings.Split(full, "::")
		resolved, _ := rustInlineTypePath(s.module, full)
		s.add(strings.TrimPrefix(parts[len(parts)-1], "r#"), rustTypeBinding{name: resolved, uncertain: gated})
	case "use_wildcard":
		s.wildcard = true
	}
}

func (s *rustTypeScope) withParameters(ctx context.Context, source string, node transit.Node) *rustTypeScope {
	parameters, ok := node.ChildByFieldName("type_parameters")
	if !ok {
		return s
	}
	scope := &rustTypeScope{parent: s, module: s.module}
	for parameter := range parameters.NamedChildren() {
		if ctx.Err() != nil {
			return scope
		}
		if name, known := parameter.ChildByFieldName("name"); parameter.Kind() == "type_parameter" && known {
			scope.add(rustName(source, name), rustTypeBinding{parameter: true})
		}
	}
	return scope
}

func (s *rustTypeScope) nominal(ctx context.Context, source string, node transit.Node, depth int) (string, bool) {
	if node == (transit.Node{}) || ctx.Err() != nil || depth >= 24 {
		return "", false
	}
	switch node.Kind() {
	case "generic_type":
		base, _ := node.ChildByFieldName("type")
		return s.nominal(ctx, source, base, depth+1)
	case "primitive_type", "type_identifier", "identifier", "scoped_type_identifier", "scoped_identifier":
		return s.nominalName(ctx, source, rustTypeText(ctx, source, node), depth)
	default:
		return "", false
	}
}

func (s *rustTypeScope) nominalName(ctx context.Context, source, name string, depth int) (string, bool) {
	if ctx.Err() != nil || depth >= 24 || name == "" || name == "_" {
		return "", false
	}
	components := strings.Split(name, "::")
	for i, component := range components {
		components[i] = strings.TrimPrefix(component, "r#")
	}
	name = strings.Join(components, "::")
	if name == "Self" {
		return "", true
	}
	first := components[0]
	if target, explicit := rustInlineTypePath(s.module, name); explicit {
		return target, false
	}
	binding, scope := s.lookup(first)
	if len(components) > 1 {
		if scope != nil && binding.name != "" && !binding.uncertain {
			return rustQualifiedName(binding.name, strings.Join(components[1:], "::")), false
		}
		return name, false
	}
	if scope != nil {
		switch {
		case binding.uncertain:
			return "?" + name, false
		case binding.parameter:
			return "", true
		case binding.alias != (transit.Node{}):
			return scope.nominal(ctx, source, binding.alias, depth+1)
		case binding.name != "":
			return binding.name, binding.declared
		}
	}
	if typeScalar(Rust, name) {
		return rustPrimitivePrefix + name, true
	}
	return rustQualifiedName(s.module, name), false
}

func (s *rustTypeScope) dependency(ctx context.Context, source string, node transit.Node) string {
	for node != (transit.Node{}) && (node.Kind() == "reference_type" || node.Kind() == "pointer_type" || node.Kind() == "dynamic_type") {
		field := "type"
		if node.Kind() == "dynamic_type" {
			field = "trait"
		}
		node, _ = node.ChildByFieldName(field)
	}
	name, _ := s.nominal(ctx, source, node, 0)
	if strings.HasPrefix(name, rustPrimitivePrefix) {
		return ""
	}
	return name
}

func (s *rustTypeScope) fields(ctx context.Context, source string, part *typePart, body transit.Node) {
	if body == (transit.Node{}) {
		return
	}
	switch body.Kind() {
	case "field_declaration_list":
		for field, gated := range rustBranchChildren(ctx, source, body, false) {
			if field.Kind() != "field_declaration" {
				continue
			}
			if gated {
				rustLimitTypePart(part, rustConditionalCompilation, MaxFieldsPerType, MaxDependenciesPerType, MaxReferencedTypes)
				continue
			}
			part.fields++
			typ, _ := field.ChildByFieldName("type")
			if name := s.dependency(ctx, source, typ); name != "" {
				part.dependencies = append(part.dependencies, name)
			}
		}
	case "ordered_field_declaration_list":
		for child := range body.NamedChildren() {
			if ctx.Err() != nil {
				return
			}
			if child.Kind() == "attribute_item" && rustConditionalAttribute(source, child) {
				rustLimitTypePart(part, rustConditionalCompilation, MaxFieldsPerType, MaxDependenciesPerType, MaxReferencedTypes)
			}
		}
		for typ := range body.ChildrenByFieldName("type") {
			if ctx.Err() != nil {
				return
			}
			part.fields++
			if name := s.dependency(ctx, source, typ); name != "" {
				part.dependencies = append(part.dependencies, name)
			}
		}
	}
}

func rustLimitTypePart(part *typePart, reason string, rules ...RuleID) {
	if part.reasons == nil {
		part.reasons = map[RuleID]string{}
	}
	for _, rule := range rules {
		part.reasons[rule] = reason
	}
}

func (s *rustTypeScope) booleanParameters(ctx context.Context, source string, node transit.Node) (int, int, []booleanParameterReference) {
	parameters, ok := node.ChildByFieldName("parameters")
	if !ok {
		return 0, 0, nil
	}
	var count, uncertain int
	var references []booleanParameterReference
	for parameter, gated := range rustBranchChildren(ctx, source, parameters, false) {
		switch parameter.Kind() {
		case "attribute_item", "self_parameter", "variadic_parameter", "line_comment", "block_comment":
			continue
		}
		pattern, _ := parameter.ChildByFieldName("pattern")
		if pattern != (transit.Node{}) && pattern.Kind() == "self" {
			continue
		}
		typ, typed := parameter.ChildByFieldName("type")
		if !typed {
			uncertain++
			continue
		}
		switch typ.Kind() {
		case "primitive_type", "type_identifier", "scoped_type_identifier":
			name, proved := s.nominal(ctx, source, typ, 0)
			if proved && name == rustPrimitivePrefix+"bool" && !gated {
				count++
			} else if !proved || name == rustPrimitivePrefix+"bool" && gated {
				uncertain++
				if !gated && name != "" && !strings.HasPrefix(name, "?") {
					references = append(references, booleanParameterReference{name: name, count: 1})
				}
			}
		}
	}
	return count, uncertain, references
}

func (s rustMetricScope) startType(ctx context.Context, source string, node transit.Node, sites *rustMetricSites) rustMetricScope {
	if s.function != "" {
		return s
	}
	name, _ := node.ChildByFieldName("name")
	part := typePart{name: rustQualifiedName(s.types.module, rustName(source, name)), start: node.StartByte(), end: node.EndByte()}
	if node.Kind() == "impl_item" {
		owner, _ := node.ChildByFieldName("type")
		part.name, _ = s.types.nominal(ctx, source, owner, 0)
		part.extension = true
		_, s.traitImpl = node.ChildByFieldName("trait")
		s.typeImpl = rustTypeText(ctx, source, owner)
	}
	if part.name == "" || strings.HasPrefix(part.name, rustPrimitivePrefix) {
		return s
	}
	if s.conditional {
		if part.extension {
			rustLimitTypePart(&part, rustConditionalCompilation, MaxMethodsPerType, MaxDependenciesPerType, MaxReferencedTypes)
		} else {
			rustLimitTypePart(&part, rustConditionalCompilation, typeRuleIDs()...)
		}
	}
	body, _ := node.ChildByFieldName("body")
	if node.Kind() == "struct_item" || node.Kind() == "union_item" {
		s.types.fields(ctx, source, &part, body)
	}
	s.typePart = len(sites.types) + 1
	s.typeContainer = body
	sites.types = append(sites.types, part)
	return s
}

func (s rustMetricScope) recordTypeMethod(ctx context.Context, source string, node, parent transit.Node, sites *rustMetricSites) {
	if s.typePart == 0 || s.typeContainer == (transit.Node{}) || !parent.Equal(s.typeContainer) || parent.Kind() != "declaration_list" {
		return
	}
	part := &sites.types[s.typePart-1]
	if s.conditional {
		rustLimitTypePart(part, rustConditionalCompilation, MaxMethodsPerType, MaxDependenciesPerType, MaxReferencedTypes)
		return
	}
	if s.traitImpl {
		return
	}
	name, _ := node.ChildByFieldName("name")
	method := rustName(source, name)
	if method == "" {
		return
	}
	result, _ := node.ChildByFieldName("return_type")
	resultType := rustTypeText(ctx, source, result)
	if part.extension && method == "new" && resultType == "Self" && !rustTypeHasReceiver(node) {
		parameters, _ := node.ChildByFieldName("parameters")
		for parameter, gated := range rustBranchChildren(ctx, source, parameters, false) {
			typ, typed := parameter.ChildByFieldName("type")
			if gated && typed {
				rustLimitTypePart(part, rustConditionalCompilation, MaxDependenciesPerType)
				continue
			}
			if dependency := s.types.dependency(ctx, source, typ); dependency != "" {
				part.dependencies = append(part.dependencies, dependency)
			}
		}
		return
	}
	part.methods = append(part.methods, method+"\x00"+s.typeImpl)
}

func rustTypeHasReceiver(node transit.Node) bool {
	parameters, ok := node.ChildByFieldName("parameters")
	if !ok {
		return false
	}
	for parameter := range parameters.NamedChildren() {
		pattern, _ := parameter.ChildByFieldName("pattern")
		if parameter.Kind() == "self_parameter" || pattern != (transit.Node{}) && pattern.Kind() == "self" {
			return true
		}
	}
	return false
}

func (s rustMetricScope) recordTypeReference(ctx context.Context, source string, node, parent transit.Node, sites *rustMetricSites) {
	if s.typePart == 0 {
		return
	}
	switch node.Kind() {
	case "type_identifier", "scoped_type_identifier", "primitive_type":
		if parent.Kind() == "scoped_type_identifier" {
			return
		}
		if declared, ok := parent.ChildByFieldName("name"); ok && node.Equal(declared) {
			switch parent.Kind() {
			case "struct_item", "enum_item", "union_item", "trait_item", "type_item", "type_parameter", "associated_type":
				return
			}
		}
	case "scoped_identifier":
		if parent.Kind() == "scoped_identifier" || parent.Kind() == "scoped_type_identifier" || parent.Kind() == "generic_type" {
			return
		}
		qualifier, _ := node.ChildByFieldName("path")
		if qualifier == (transit.Node{}) || qualifier.Kind() != "identifier" {
			return
		}
		binding, _ := s.types.lookup(rustName(source, qualifier))
		if !binding.declared && binding.alias == (transit.Node{}) {
			return
		}
		node = qualifier
	default:
		return
	}
	part := &sites.types[s.typePart-1]
	if s.conditional {
		rustLimitTypePart(part, rustConditionalCompilation, MaxReferencedTypes)
		return
	}
	if target, _ := s.types.nominal(ctx, source, node, 0); target != "" && !strings.HasPrefix(target, rustPrimitivePrefix) {
		part.references = append(part.references, target)
	}
}
