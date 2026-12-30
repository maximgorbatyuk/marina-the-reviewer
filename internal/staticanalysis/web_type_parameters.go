package staticanalysis

import (
	"strings"
	"unicode"

	"github.com/xo/transit"
)

type webBooleanKind uint8

const (
	webBooleanUnknown webBooleanKind = iota
	webBoolean
	webNonBoolean
)

func (m *webTypeCollector) booleanParameters(node transit.Node, path webTypePath) (int, int, int, []booleanParameterReference) {
	var docs map[string]string
	if !m.typed {
		docs = m.parameterDocTypes(node)
	}
	var boolean, unknown, dynamic int
	var references []booleanParameterReference
	classify := func(parameter transit.Node) {
		if webTrivia(parameter.Kind()) || m.ctx.Err() != nil {
			return
		}
		if pattern, ok := parameter.ChildByFieldName("pattern"); ok && pattern.Kind() == "this" {
			return
		}
		kind := webBooleanUnknown
		if annotation, ok := parameter.ChildByFieldName("type"); ok {
			kind = m.booleanKind(annotation, path.scope, 0)
			if m.typed && kind == webBooleanUnknown {
				if reference := m.booleanImport(annotation, path.scope, 0); reference != "" {
					references = append(references, booleanParameterReference{name: reference, count: 1})
				}
			}
		} else if value, ok := parameter.ChildByFieldName("value"); m.typed && ok && m.provenPrimitiveInitializer(value) {
			kind = webNonBoolean
			if value.Kind() == "true" || value.Kind() == "false" {
				kind = webBoolean
			} else if value.Kind() == "null" {
				kind = webBooleanUnknown
			}
		} else if declared := docs[webParameterName(m.source, parameter)]; declared != "" {
			if declared == "any" || declared == "unknown" {
				dynamic++
			} else {
				kind = m.booleanNamed(declared, path.scope, 0)
			}
		} else if !m.typed {
			dynamic++
		}
		switch kind {
		case webBoolean:
			boolean++
		case webBooleanUnknown:
			unknown++
		}
	}
	if parameters, ok := node.ChildByFieldName("parameters"); ok {
		for parameter := range parameters.NamedChildren() {
			classify(parameter)
		}
	} else if parameter, ok := node.ChildByFieldName("parameter"); ok {
		classify(parameter)
	}
	return boolean, unknown, dynamic, references
}

func (m *webTypeCollector) booleanImport(node transit.Node, scope *webTypeScope, depth int) string {
	if depth >= 32 || node == (transit.Node{}) || m.ctx.Err() != nil {
		return ""
	}
	switch node.Kind() {
	case "type_annotation", "parenthesized_type":
		child, _ := webFirstTypeChild(node)
		return m.booleanImport(child, scope, depth+1)
	case "type_identifier", "nested_type_identifier":
		first, member, qualified := strings.Cut(webTypeName(m.source, node), ".")
		binding, declaration := scope.lookup(first)
		if declaration == nil || binding.parameter || binding.nominal {
			return ""
		}
		if !qualified && binding.alias != (transit.Node{}) {
			return m.booleanImport(binding.alias, declaration, depth+1)
		}
		module, exported, imported := strings.Cut(binding.target, "#")
		if imported && (strings.HasPrefix(module, "./") || strings.HasPrefix(module, "../")) {
			if qualified && exported == "" {
				return module + "#" + member
			}
			if !qualified && exported != "" {
				return binding.target
			}
		}
	}
	return ""
}

func (m *webTypeCollector) booleanNamed(name string, scope *webTypeScope, depth int) webBooleanKind {
	if depth >= 32 {
		return webBooleanUnknown
	}
	if name == "boolean" {
		return webBoolean
	}
	if name == "any" || name == "unknown" {
		return webBooleanUnknown
	}
	if webIntrinsicType(name) {
		return webNonBoolean
	}
	binding, owner := scope.lookup(name)
	if owner == nil || binding.parameter {
		return webBooleanUnknown
	}
	if binding.nominal {
		return webNonBoolean
	}
	return m.booleanKind(binding.alias, owner, depth+1)
}

func (m *webTypeCollector) booleanKind(node transit.Node, scope *webTypeScope, depth int) webBooleanKind {
	if depth >= 32 || node == (transit.Node{}) || m.ctx.Err() != nil {
		return webBooleanUnknown
	}
	switch node.Kind() {
	case "type_annotation", "parenthesized_type":
		child, _ := webFirstTypeChild(node)
		return m.booleanKind(child, scope, depth+1)
	case "predefined_type", "type_identifier":
		return m.booleanNamed(webTypeName(m.source, node), scope, depth+1)
	case "literal_type":
		literal, exists := webFirstTypeChild(node)
		if exists && (literal.Kind() == "true" || literal.Kind() == "false") {
			return webBoolean
		}
		return webNonBoolean
	case "union_type":
		kind := webBoolean
		for child := range node.NamedChildren() {
			if webTrivia(child.Kind()) || child.Kind() == "predefined_type" && child.Text(m.source) == "never" {
				continue
			}
			switch m.booleanKind(child, scope, depth+1) {
			case webNonBoolean:
				return webNonBoolean
			case webBooleanUnknown:
				kind = webBooleanUnknown
			}
		}
		return kind
	case "object_type", "array_type", "tuple_type", "function_type", "constructor_type", "template_literal_type":
		return webNonBoolean
	}
	return webBooleanUnknown
}

func webParameterName(source []byte, node transit.Node) string {
	switch node.Kind() {
	case "identifier":
		return webTypeName(source, node)
	case "required_parameter", "optional_parameter":
		if pattern, ok := node.ChildByFieldName("pattern"); ok && pattern.Kind() == "identifier" {
			return webTypeName(source, pattern)
		}
	case "assignment_pattern":
		if left, ok := node.ChildByFieldName("left"); ok && left.Kind() == "identifier" {
			return webTypeName(source, left)
		}
	}
	return ""
}

func (m *webTypeCollector) parameterDocTypes(node transit.Node) map[string]string {
	comments := m.directJSDoc(node)
	if comments == "" {
		return nil
	}
	types := make(map[string]string)
	for _, line := range webJSDocLines(comments) {
		tag, body, _ := strings.Cut(line, " ")
		if tag != "@param" && tag != "@arg" && tag != "@argument" {
			continue
		}
		annotation, remaining := webJSDocType(body)
		if remaining == "" {
			continue
		}
		name := strings.TrimSpace(remaining)
		if tail, optional := strings.CutPrefix(name, "["); optional {
			name, _, _ = strings.Cut(tail, "]")
			name, _, _ = strings.Cut(name, "=")
		} else if end := strings.IndexFunc(name, unicode.IsSpace); end >= 0 {
			name = name[:end]
		}
		name = strings.TrimSpace(name)
		if !webDocIdentifier(name) {
			continue
		}
		if old, exists := types[name]; exists && old != annotation {
			types[name] = ""
		} else {
			types[name] = annotation
		}
	}
	return types
}

func (m *webTypeCollector) fieldDocType(node transit.Node) string {
	var found string
	for _, line := range webJSDocLines(m.directJSDoc(node)) {
		tag, body, _ := strings.Cut(line, " ")
		if tag != "@type" {
			continue
		}
		name, _ := webJSDocType(body)
		if name == "" || found != "" && found != name {
			return ""
		}
		found = name
	}
	return found
}

func (m *webTypeCollector) directJSDoc(node transit.Node) string {
	if parent, exists := node.Parent(); exists && parent.Kind() == "variable_declarator" {
		value, ok := parent.ChildByFieldName("value")
		statement, declaration := parent.Parent()
		if ok && value.Equal(node) && declaration && (statement.Kind() == "lexical_declaration" || statement.Kind() == "variable_declaration") {
			count := 0
			for child := range statement.NamedChildren() {
				if child.Kind() == "variable_declarator" {
					count++
				}
			}
			if count == 1 {
				node = statement
			}
		}
	}
	if parent, exists := node.Parent(); exists && parent.Kind() == "export_statement" {
		node = parent
	}
	comment, exists := node.PrevNamedSibling()
	if !exists || comment.Kind() != "comment" || comment.EndByte() > node.StartByte() ||
		comment.EndByte()-comment.StartByte() > 8192 {
		return ""
	}
	between := string(m.source[comment.EndByte():node.StartByte()])
	if strings.TrimSpace(between) != "" || strings.Count(between, "\n") > 1 {
		return ""
	}
	text, ok := strings.CutPrefix(comment.Text(m.source), "/**")
	if !ok || strings.HasPrefix(text, "*") {
		return ""
	}
	text, _ = strings.CutSuffix(text, "*/")
	return text
}

func webJSDocLines(text string) []string {
	var lines []string
	fenced := false
	for raw := range strings.SplitSeq(text, "\n") {
		line := strings.TrimSpace(raw)
		line, _ = strings.CutPrefix(line, "*")
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") {
			fenced = !fenced
			continue
		}
		if !fenced && strings.HasPrefix(line, "@") {
			if space := strings.IndexFunc(line, unicode.IsSpace); space >= 0 {
				lines = append(lines, line[:space]+" "+line[space+1:])
			}
		}
	}
	return lines
}

func webJSDocType(body string) (string, string) {
	start, ok := strings.CutPrefix(strings.TrimSpace(body), "{")
	if !ok {
		return "", ""
	}
	name, remaining, closed := strings.Cut(start, "}")
	name = strings.TrimSpace(name)
	if !closed {
		return "", ""
	}
	for part := range strings.SplitSeq(name, ".") {
		if !webDocIdentifier(part) {
			return "", remaining
		}
	}
	return name, remaining
}

func webDocIdentifier(name string) bool {
	if name == "" {
		return false
	}
	for i, char := range name {
		if char != '_' && char != '$' && !unicode.IsLetter(char) && (i == 0 || !unicode.IsDigit(char)) {
			return false
		}
	}
	return true
}
