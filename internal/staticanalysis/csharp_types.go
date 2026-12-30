package staticanalysis

import (
	"maps"
	"strconv"
	"strings"

	"github.com/dobbo-ca/gositter"
)

type csharpAliases struct {
	declarations map[string]gositter.Node
	outer        *csharpAliases
}

func (m *csharpMetrics) csharpNamespaceImports(nodes []gositter.Node) map[string]string {
	imports := map[string]string{}
	for _, directive := range nodes {
		if m.ctx.Err() != nil {
			break
		}
		if directive.Kind() != "using_directive" {
			continue
		}
		var global, static bool
		for _, child := range directive.Children(nil) {
			switch child.Kind() {
			case "global":
				global = true
			case "static":
				static = true
			}
		}
		if alias := directive.ChildByFieldName("name"); !alias.IsNull() {
			if global && directive.NamedChildCount() >= 2 {
				if target := m.csharpSignatureType(directive.NamedChild(directive.NamedChildCount()-1), nil); target != "" {
					imports["global:"+m.codeName(alias)] = target
				}
			}
			continue
		}
		if !static && directive.NamedChildCount() == 1 {
			if name := m.csharpNominalType(directive.NamedChild(0), nil); name != "" {
				imports["namespace:"+name] = name
			}
		}
	}
	return imports
}

func (m *csharpMetrics) typeAliases(nodes []gositter.Node, outer *csharpAliases) *csharpAliases {
	var aliases *csharpAliases
	for _, node := range nodes {
		if m.ctx.Err() != nil {
			break
		}
		if node.Kind() != "using_directive" {
			continue
		}
		name := node.ChildByFieldName("name")
		if name.IsNull() || node.NamedChildCount() < 2 {
			continue
		}
		value := node.NamedChild(node.NamedChildCount() - 1)
		if value.IsNull() || value.StartByte() <= name.StartByte() {
			continue
		}
		if aliases == nil {
			aliases = &csharpAliases{declarations: map[string]gositter.Node{}, outer: outer}
		}
		aliases.declarations[m.codeName(name)] = value
	}
	if aliases == nil {
		return outer
	}
	return aliases
}

func csharpAlias(name string, scope *csharpAliases) (gositter.Node, *csharpAliases) {
	for ; scope != nil; scope = scope.outer {
		if declaration := scope.declarations[name]; !declaration.IsNull() {
			return declaration, scope.outer
		}
	}
	return gositter.Node{}, nil
}

func (m *csharpMetrics) csharpTypeParameters(outer map[string]bool, node gositter.Node) map[string]bool {
	list := csharpChild(node, "type_parameter_list")
	if list.IsNull() {
		return outer
	}
	parameters := maps.Clone(outer)
	if parameters == nil {
		parameters = map[string]bool{}
	}
	for _, parameter := range list.NamedChildren(nil) {
		if name := parameter.ChildByFieldName("name"); !name.IsNull() {
			parameters[m.codeName(name)] = true
		}
	}
	return parameters
}

func (m *csharpMetrics) csharpTypePart(node gositter.Node, scope csharpScope) typePart {
	part := typePart{
		name:  csharpQualified(scope.namespace, scope.owner),
		start: int(node.StartByte()), end: int(node.EndByte()),
	}
	part.partial = m.csharpHasModifier(node, "partial")
	if args := csharpChild(node, "parameter_list"); !args.IsNull() {
		m.csharpConstructorTypes(&part, args, scope)
	}
	body := node.ChildByFieldName("body")
	if body.IsNull() {
		return part
	}
	for _, member := range body.NamedChildren(nil) {
		if m.ctx.Err() != nil {
			break
		}
		switch member.Kind() {
		case "field_declaration":
			declaration := csharpChild(member, "variable_declaration")
			if declaration.IsNull() {
				continue
			}
			for _, declarator := range declaration.NamedChildren(nil) {
				if declarator.Kind() == "variable_declarator" {
					part.fields++
				}
			}
			m.addCSharpDependency(&part, declaration.ChildByFieldName("type"), scope)
		case "enum_member_declaration":
			part.fields++
		case "method_declaration", "operator_declaration", "conversion_operator_declaration":
			// A partial implementation contributes the method already owned by its definition.
			if member.Kind() == "method_declaration" && m.csharpHasModifier(member, "partial") && !member.ChildByFieldName("body").IsNull() {
				continue
			}
			part.methods = append(part.methods, m.csharpMemberKey(member, scope))
		case "constructor_declaration":
			m.csharpConstructorTypes(&part, member.ChildByFieldName("parameters"), scope)
		}
	}
	return part
}

func (m *csharpMetrics) csharpHasModifier(node gositter.Node, modifier string) bool {
	for _, child := range node.NamedChildren(nil) {
		if child.Kind() == "modifier" && m.text(child) == modifier {
			return true
		}
	}
	return false
}

func (m *csharpMetrics) csharpMemberKey(member gositter.Node, scope csharpScope) string {
	name := m.codeName(csharpChild(member, "explicit_interface_specifier")) + m.codeName(member.ChildByFieldName("name"))
	switch member.Kind() {
	case "operator_declaration":
		name = "operator " + m.codeName(member.ChildByFieldName("operator"))
	case "conversion_operator_declaration":
		name = "operator " + m.csharpSignatureType(member.ChildByFieldName("type"), scope.aliases)
	}
	var key strings.Builder
	key.WriteString(name)
	key.WriteByte('/')
	key.WriteString(strconv.Itoa(csharpTypeArity(member)))
	parameters := member.ChildByFieldName("parameters")
	if parameters.IsNull() {
		return key.String()
	}
	for _, child := range parameters.Children(nil) {
		switch child.Kind() {
		case "parameter":
			key.WriteByte(':')
			if m.csharpReferenceParameter(child) {
				key.WriteByte('&')
			}
			key.WriteString(m.csharpSignatureType(child.ChildByFieldName("type"), scope.aliases))
		case "params":
			key.WriteByte(':')
			key.WriteString(m.csharpSignatureType(parameters.ChildByFieldName("type"), scope.aliases))
		}
	}
	return key.String()
}

func (m *csharpMetrics) csharpSignatureType(node gositter.Node, aliases *csharpAliases) string {
	if node.IsNull() || node.Kind() == "comment" || m.ctx.Err() != nil {
		return ""
	}
	for csharpKind(node) == "identifier" {
		target, inheritance := csharpAlias(m.text(node), aliases)
		if target.IsNull() {
			break
		}
		node, aliases = target, inheritance
	}
	if m.csharpBooleanType(node, aliases) {
		return "bool"
	}
	if scalar := csharpScalarKeyword(m.csharpNominalType(node, aliases)); scalar != "" {
		return scalar
	}
	return strings.TrimPrefix(m.codeName(node), "global::")
}

func (m *csharpMetrics) csharpConstructorTypes(part *typePart, arguments gositter.Node, scope csharpScope) {
	if arguments.IsNull() {
		return
	}
	for _, parameter := range arguments.Children(nil) {
		switch parameter.Kind() {
		case "parameter":
			m.addCSharpDependency(part, parameter.ChildByFieldName("type"), scope)
		case "params":
			m.addCSharpDependency(part, arguments.ChildByFieldName("type"), scope)
		}
	}
}

func (m *csharpMetrics) addCSharpDependency(part *typePart, typ gositter.Node, scope csharpScope) {
	for csharpTypeWrapper(typ) {
		if m.ctx.Err() != nil {
			return
		}
		typ = typ.ChildByFieldName("type")
	}
	if name := m.csharpNominalType(typ, scope.aliases); name != "" && !scope.typeParameters[name] && !csharpScalarName(name) {
		part.dependencies = append(part.dependencies, name)
	}
}

func (m *csharpMetrics) csharpTypeReferences(node gositter.Node, scope csharpScope) {
	if scope.typePart < 0 {
		return
	}
	part := &m.typeParts[scope.typePart]
	kind := node.Kind()
	if kind == "base_list" || kind == "explicit_interface_specifier" || kind == "type_argument_list" || kind == "type_parameter_constraint" {
		for _, child := range node.NamedChildren(nil) {
			m.csharpReferencedType(part, child, scope)
		}
		return
	}
	if csharpTypeWrapper(node) || kind == "tuple_element" || kind == "using_directive" {
		return
	}
	m.csharpReferencedType(part, node.ChildByFieldName("type"), scope)
	m.csharpReferencedType(part, node.ChildByFieldName("returns"), scope)
	if kind == "as_expression" || kind == "is_expression" {
		m.csharpReferencedType(part, node.ChildByFieldName("right"), scope)
	}
}

func (m *csharpMetrics) csharpReferencedType(part *typePart, node gositter.Node, scope csharpScope) {
	m.csharpReferencedTypeAt(part, node, scope, 0)
}

func (m *csharpMetrics) csharpReferencedTypeAt(part *typePart, node gositter.Node, scope csharpScope, depth int) {
	if node.IsNull() || m.ctx.Err() != nil {
		return
	}
	if depth > maxCSharpTreeDepth {
		m.reason = "structural_budget_limit"
		return
	}
	if csharpTypeWrapper(node) || node.Kind() == "tuple_element" || node.Kind() == "primary_constructor_base_type" {
		if typ := node.ChildByFieldName("type"); !typ.IsNull() {
			m.csharpReferencedTypeAt(part, typ, scope, depth+1)
		}
		return
	}
	if node.Kind() == "tuple_type" {
		for _, child := range node.NamedChildren(nil) {
			m.csharpReferencedTypeAt(part, child, scope, depth+1)
		}
		return
	}
	if node.Kind() == "identifier" {
		name := m.text(node)
		if scope.typeParameters[name] {
			return
		}
		if target, outer := csharpAlias(name, scope.aliases); !target.IsNull() {
			scope.aliases = outer
			m.csharpReferencedTypeAt(part, target, scope, depth+1)
			return
		}
	}
	if name := m.csharpNominalType(node, scope.aliases); name != "" && !csharpScalarName(name) {
		part.references = append(part.references, name)
	}
	if args := csharpChild(node, "type_argument_list"); !args.IsNull() {
		for _, argument := range args.NamedChildren(nil) {
			m.csharpReferencedTypeAt(part, argument, scope, depth+1)
		}
	}
}

func csharpTypeWrapper(node gositter.Node) bool {
	switch csharpKind(node) {
	case "array_type", "nullable_type", "pointer_type", "ref_type":
		return true
	}
	return false
}

func (m *csharpMetrics) csharpNominalType(node gositter.Node, aliases *csharpAliases) string {
	return m.csharpNominalTypeAt(node, aliases, 0)
}

func (m *csharpMetrics) csharpNominalTypeAt(node gositter.Node, aliases *csharpAliases, depth int) string {
	if node.IsNull() || m.ctx.Err() != nil {
		return ""
	}
	if depth > maxCSharpTreeDepth {
		m.reason = "structural_budget_limit"
		return ""
	}
	switch node.Kind() {
	case "identifier":
		name := m.text(node)
		if target, outer := csharpAlias(name, aliases); !target.IsNull() {
			return m.csharpNominalTypeAt(target, outer, depth+1)
		}
		return name
	case "generic_name":
		name := m.codeName(node.NamedChild(0))
		if arguments := csharpChild(node, "type_argument_list"); !arguments.IsNull() {
			arity := 1
			for _, token := range arguments.Children(nil) {
				if token.Kind() == "," {
					arity++
				}
			}
			name += "`" + strconv.Itoa(arity)
		}
		return name
	case "qualified_name":
		qualifier := m.csharpNominalTypeAt(node.ChildByFieldName("qualifier"), aliases, depth+1)
		name := m.csharpNominalTypeAt(node.ChildByFieldName("name"), nil, depth+1)
		return csharpQualified(qualifier, name)
	case "alias_qualified_name":
		qualifier := m.codeName(node.ChildByFieldName("alias"))
		name := m.csharpNominalTypeAt(node.ChildByFieldName("name"), nil, depth+1)
		if qualifier == "global" {
			return name
		}
		if target, outer := csharpAlias(qualifier, aliases); !target.IsNull() {
			return csharpQualified(m.csharpNominalTypeAt(target, outer, depth+1), name)
		}
		return qualifier + "::" + name
	}
	return ""
}

func csharpScalarName(name string) bool {
	return csharpScalarKeyword(name) != ""
}

var csharpScalarKeywords = map[string]string{
	"System.Boolean": "bool", "System.Byte": "byte", "System.SByte": "sbyte", "System.Char": "char", "System.Decimal": "decimal",
	"System.Double": "double", "System.Single": "float", "System.Int16": "short", "System.Int32": "int", "System.Int64": "long",
	"System.UInt16": "ushort", "System.UInt32": "uint", "System.UInt64": "ulong", "System.IntPtr": "nint", "System.UIntPtr": "nuint",
	"System.String": "string", "System.Object": "object", "System.Void": "void",
}

func csharpScalarKeyword(name string) string { return csharpScalarKeywords[name] }

func (m *csharpMetrics) csharpBooleanType(node gositter.Node, aliases *csharpAliases) bool {
	if node.IsNull() || m.ctx.Err() != nil {
		return false
	}
	switch node.Kind() {
	case "predefined_type":
		return m.text(node) == "bool"
	case "identifier":
		if target, outer := csharpAlias(m.text(node), aliases); !target.IsNull() {
			return m.csharpBooleanType(target, outer)
		}
	case "qualified_name", "alias_qualified_name":
		return m.csharpNominalType(node, aliases) == "System.Boolean"
	}
	return false
}

func (m *csharpMetrics) csharpBooleanParameters(parameters, valueType gositter.Node, scope csharpScope) (known, unknown int, references []booleanParameterReference) {
	add := func(typ gositter.Node) {
		switch csharpKind(typ) {
		case "", "implicit_type":
			unknown++
		case "identifier":
			name := m.text(typ)
			if scope.typeParameters[name] {
				return
			}
			if target, outer := csharpAlias(name, scope.aliases); !target.IsNull() {
				if m.csharpBooleanType(target, outer) {
					known++
				}
				return
			}
			unknown++
			if name != "dynamic" {
				references = append(references, booleanParameterReference{name: name, count: 1})
			}
		case "qualified_name", "alias_qualified_name":
			if m.csharpBooleanType(typ, scope.aliases) {
				known++
				return
			}
			name := strings.Replace(m.codeName(typ), "::", ".", 1)
			qualifier, suffix, qualified := strings.Cut(name, ".")
			if qualified && suffix == "Boolean" && qualifier != "global" && !scope.typeParameters[qualifier] {
				if target, _ := csharpAlias(qualifier, scope.aliases); target.IsNull() {
					unknown++
					references = append(references, booleanParameterReference{name: name, count: 1})
				}
			}
		default:
			if m.csharpBooleanType(typ, scope.aliases) {
				known++
			}
		}
	}
	if !valueType.IsNull() {
		add(valueType)
	}
	switch csharpKind(parameters) {
	case "":
	case "implicit_parameter":
		unknown++
	default:
		for _, parameter := range parameters.NamedChildren(nil) {
			if parameter.Kind() == "parameter" {
				add(parameter.ChildByFieldName("type"))
			}
		}
	}
	return known, unknown, references
}
