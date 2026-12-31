package staticanalysis

import (
	"context"
	"maps"
	"strconv"
	"strings"

	"github.com/xo/transit"
)

func javaTypeParts(ctx context.Context, root transit.Node, input javaLexicalInput, packageName string) ([]typePart, map[string]string) {
	var parts []typePart
	var walk func(transit.Node, string, int, map[string]bool, bool)
	walk = func(node transit.Node, parent string, index int, parameters map[string]bool, insideName bool) {
		if ctx.Err() != nil {
			return
		}
		kind := node.Kind()
		if list, ok := node.ChildByFieldName("type_parameters"); ok {
			parameters = javaTypeParameters(parameters, list, input.data)
		}
		if javaTypeDeclaration(kind) {
			name, _ := node.ChildByFieldName("name")
			if name == (transit.Node{}) {
				return
			}
			owner := packageName
			if index >= 0 {
				owner = parts[index].name
			}
			if parent != "program" && !javaTypeBody(parent) {
				if index >= 0 {
					part := &parts[index]
					if part.reasons == nil {
						part.reasons = map[RuleID]string{}
					}
					part.reasons[MaxReferencedTypes] = "java_local_type_scope_unresolved"
				}
				return
			}
			index = len(parts)
			part := typePart{
				name:  javaQualifiedName(owner, javaDeclarationTypeName(node, name, input.data)),
				start: input.originalOffset(node.StartByte()), end: input.originalOffset(node.EndByte()),
			}
			if kind == "interface_declaration" {
				part.javaSAM = javaFunctionalInterface(ctx, node, input.data)
			}
			if kind == "record_declaration" {
				if list, ok := node.ChildByFieldName("parameters"); ok {
					part.fields, _ = javaParameterSignature(ctx, list, input.data)
					javaConstructorTypes(&part, list, input.data, parameters)
				}
			}
			parts = append(parts, part)
		} else if index >= 0 && javaTypeBody(parent) {
			javaTypeMember(ctx, &parts[index], node, input.data, parameters)
		}
		if index >= 0 && javaNominalNode(kind) {
			if !insideName {
				name := javaNominalType(node, input.data)
				if name != "" && name != "var" && !parameters[name] {
					parts[index].references = append(parts[index].references, name)
				}
			}
			insideName = true
		} else if kind == "type_arguments" {
			insideName = false
		}
		for child := range node.NamedChildren() {
			if kind == "object_creation_expression" && child.Kind() == "class_body" || kind == "enum_constant" && child.Kind() == "class_body" {
				continue
			}
			walk(child, kind, index, parameters, insideName)
		}
	}
	walk(root, "", -1, nil, false)
	return parts, javaTypeImports(ctx, root, input.data)
}

func javaTypeDeclaration(kind string) bool {
	switch kind {
	case "class_declaration", "interface_declaration", "record_declaration", "enum_declaration", "annotation_type_declaration":
		return true
	}
	return false
}

func javaTypeBody(kind string) bool {
	switch kind {
	case "class_body", "interface_body", "enum_body", "enum_body_declarations", "annotation_type_body":
		return true
	}
	return false
}

func javaDeclarationTypeName(node, name transit.Node, source []byte) string {
	spelling := name.Text(source)
	if list, ok := node.ChildByFieldName("type_parameters"); ok {
		spelling += "`" + strconv.Itoa(javaTypeArity(list))
	}
	return spelling
}

func javaTypeParameters(outer map[string]bool, list transit.Node, source []byte) map[string]bool {
	parameters := maps.Clone(outer)
	if parameters == nil {
		parameters = map[string]bool{}
	}
	for parameter := range list.NamedChildren() {
		if parameter.Kind() != "type_parameter" {
			continue
		}
		for name := range parameter.NamedChildren() {
			if name.Kind() == "type_identifier" {
				parameters[name.Text(source)] = true
				break
			}
		}
	}
	return parameters
}

func javaTypeMember(ctx context.Context, part *typePart, member transit.Node, source []byte, parameters map[string]bool) {
	switch member.Kind() {
	case "field_declaration", "constant_declaration":
		for range member.ChildrenByFieldName("declarator") {
			part.fields++
		}
		if typ, ok := member.ChildByFieldName("type"); ok {
			addJavaDependency(part, typ, source, parameters)
		}
	case "enum_constant":
		part.fields++
	case "method_declaration", "annotation_type_element_declaration":
		if name, ok := member.ChildByFieldName("name"); ok {
			args, _ := member.ChildByFieldName("parameters")
			_, signature := javaParameterSignature(ctx, args, source)
			part.methods = append(part.methods, name.Text(source)+"/"+signature)
		}
	case "constructor_declaration":
		if args, ok := member.ChildByFieldName("parameters"); ok {
			javaConstructorTypes(part, args, source, parameters)
		}
	}
}

func javaConstructorTypes(part *typePart, list transit.Node, source []byte, parameters map[string]bool) {
	for parameter := range list.NamedChildren() {
		if typ, ok := parameter.ChildByFieldName("type"); ok {
			addJavaDependency(part, typ, source, parameters)
		} else if parameter.Kind() == "spread_parameter" {
			for child := range parameter.NamedChildren() {
				addJavaDependency(part, child, source, parameters)
			}
		}
	}
}

func addJavaDependency(part *typePart, typ transit.Node, source []byte, parameters map[string]bool) {
	if name := javaNominalType(typ, source); name != "" && !parameters[name] {
		part.dependencies = append(part.dependencies, name)
	}
}

func javaNominalNode(kind string) bool {
	return kind == "type_identifier" || kind == "scoped_type_identifier" || kind == "generic_type"
}

func javaNominalType(node transit.Node, source []byte) string {
	switch node.Kind() {
	case "type_identifier":
		return node.Text(source)
	case "array_type":
		if element, ok := node.ChildByFieldName("element"); ok {
			return javaNominalType(element, source)
		}
	case "scoped_type_identifier", "generic_type":
		var name string
		for child := range node.NamedChildren() {
			if part := javaNominalType(child, source); part != "" {
				name = javaQualifiedName(name, part)
			}
			if child.Kind() == "type_arguments" {
				if arity := javaTypeArity(child); arity != 0 {
					name += "`" + strconv.Itoa(arity)
				}
			}
		}
		return name
	}
	return ""
}

func javaTypeArity(list transit.Node) int {
	count := 0
	for child := range list.NamedChildren() {
		if !javaComment(child.Kind()) {
			count++
		}
	}
	return count
}

func javaTypeImports(ctx context.Context, root transit.Node, source []byte) map[string]string {
	aliases := map[string]string{}
	for node := range root.NamedChildren() {
		if ctx.Err() != nil {
			break
		}
		if node.Kind() != "import_declaration" {
			continue
		}
		var imported transit.Node
		var wildcard bool
		for child := range node.Children() {
			switch child.Kind() {
			case "scoped_identifier", "identifier":
				imported = child
			case "static":
				imported = transit.Node{}
			case "asterisk":
				wildcard = true
			}
			if child.Kind() == "static" {
				break
			}
		}
		if imported == (transit.Node{}) {
			continue
		}
		qualified := javaSignaturePart(ctx, imported, source)
		if wildcard {
			aliases["namespace:"+qualified] = qualified
		} else if at := strings.LastIndexByte(qualified, '.'); at >= 0 {
			aliases[qualified[at+1:]] = qualified
		}
	}
	return aliases
}

func javaBooleanParameters(parameters transit.Node, source []byte) (known, unknown int) {
	if parameters == (transit.Node{}) {
		return 0, 0
	}
	if parameters.Kind() == "identifier" {
		return 0, 1
	}
	for parameter := range parameters.NamedChildren() {
		switch parameter.Kind() {
		case "identifier":
			unknown++
		case "formal_parameter":
			if _, array := parameter.ChildByFieldName("dimensions"); array {
				continue
			}
			typ, ok := parameter.ChildByFieldName("type")
			switch {
			case !ok || typ.Kind() == "type_identifier" && typ.Text(source) == "var":
				unknown++
			case typ.Kind() == "boolean_type":
				known++
			}
		}
	}
	return known, unknown
}
