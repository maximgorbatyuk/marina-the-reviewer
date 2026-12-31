package staticanalysis

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/xo/transit"
)

type webDuplicateCollector struct {
	source           []byte
	shapeBudget      int
	commonJS         bool
	requireWritten   bool
	loaderUnproved   bool
	candidates       []webDuplicateCandidate
	boundaryEnds     map[int]bool
	excluded         map[int]bool
	requireSources   map[int]bool
	jestProxyGlobals bool
}

type webDuplicateCandidate struct {
	span        branchSpan
	template    bool
	jsx         bool
	jsxEntities bool
}

func (d *webDuplicateCollector) note(node, parent transit.Node) {
	switch node.Kind() {
	case "expression_statement", "return_statement", "throw_statement", "break_statement", "continue_statement",
		"debugger_statement", "do_statement", "lexical_declaration", "variable_declaration", "public_field_definition",
		"field_definition", "type_alias_declaration", "import_statement", "export_statement":
		if d.boundaryEnds != nil {
			d.boundaryEnds[node.EndByte()] = true
		}
	case "call_expression":
		target, _ := node.ChildByFieldName("function")
		arguments, _ := node.ChildByFieldName("arguments")
		switch {
		case arguments.Kind() == "template_string":
			d.exclude(arguments)
		case target.Kind() == "import":
			d.exclude(webLoaderArgument(arguments))
		case webRequireIdentifier(d.source, webUnwrapValue(target)):
			if argument := webLoaderArgument(arguments); argument != (transit.Node{}) {
				if d.requireSources == nil {
					d.requireSources = make(map[int]bool)
				}
				d.requireSources[argument.StartByte()] = true
			}
		}
	case "string", "template_string":
		switch parent.Kind() {
		case "import_statement", "export_statement", "import_require_clause":
			if source, ok := parent.ChildByFieldName("source"); ok && source.Equal(node) {
				return
			}
		case "import_specifier", "export_specifier", "literal_type", "module":
			return
		}
		template := node.Kind() == "template_string"
		if !d.excluded[node.StartByte()] && (!template || !webHasDirectChild(node, "template_substitution")) {
			jsx := parent.Kind() == "jsx_attribute"
			d.candidates = append(d.candidates, webDuplicateCandidate{
				span: webBranchSpan(node), template: template, jsx: jsx, jsxEntities: jsx && webHasDirectChild(node, "html_character_reference"),
			})
		}
	}
}

func (d *webDuplicateCollector) exclude(node transit.Node) {
	if node == (transit.Node{}) {
		return
	}
	if d.excluded == nil {
		d.excluded = make(map[int]bool)
	}
	d.excluded[node.StartByte()] = true
}

func webLoaderArgument(arguments transit.Node) transit.Node {
	if arguments.Kind() == "arguments" {
		first, _ := webFirstTypeChild(arguments)
		first = webUnwrapValue(first)
		if first.Kind() == "string" || first.Kind() == "template_string" && !webHasDirectChild(first, "template_substitution") {
			return first
		}
	}
	return transit.Node{}
}

func webRequireIdentifier(source []byte, node transit.Node) bool {
	return node.Kind() == "identifier" && webIdentifierText(node.Text(source)) == "require"
}

func (m *webSemanticCollector) webCommonJS(root transit.Node, scope *webValueScope) bool {
	if scope.dynamic {
		return false
	}
	commonJS := false
	for child := range root.NamedChildren() {
		if !m.consume() {
			return false
		}
		switch child.Kind() {
		case "import_statement":
			if !webHasDirectChild(child, "import_require_clause") {
				return false
			}
		case "export_statement":
			if !webHasDirectChild(child, "=") {
				return false
			}
			commonJS = true
		case "expression_statement":
			expression, _ := webFirstTypeChild(child)
			if expression.Kind() == "assignment_expression" && m.webCommonJSExport(expression, scope) {
				commonJS = true
			}
		}
	}
	return commonJS
}

func (m *webSemanticCollector) webCommonJSExport(assignment transit.Node, scope *webValueScope) bool {
	target, _ := assignment.ChildByFieldName("left")
	if target.Kind() != "member_expression" {
		return false
	}
	receiver, _ := target.ChildByFieldName("object")
	if receiver.Kind() != "identifier" {
		return false
	}
	switch name := m.identifier(receiver); name {
	case "module":
		property, _ := target.ChildByFieldName("property")
		return property.Kind() == "property_identifier" && webIdentifierText(property.Text(m.source)) == "exports" && scope.resolve(name, false) == nil
	case "exports":
		return scope.resolve(name, false) == nil
	}
	return false
}

func (m *webSemanticCollector) noteDuplicateLoader(node transit.Node, scope *webValueScope) {
	var writeField string
	switch node.Kind() {
	case "call_expression":
		target, _ := node.ChildByFieldName("function")
		if !webRequireIdentifier(m.source, webUnwrapValue(target)) {
			return
		}
		arguments, _ := node.ChildByFieldName("arguments")
		argument := webLoaderArgument(arguments)
		if argument == (transit.Node{}) {
			return
		}
		for current := scope; current != nil; current = current.parent {
			if current.dynamic {
				m.duplicates.loaderUnproved = true
				return
			}
			if binding := current.values["require"]; binding != nil {
				if !webCommonJSWrapperRequire(binding) {
					delete(m.duplicates.requireSources, argument.StartByte())
				} else if binding.ambiguous {
					m.duplicates.loaderUnproved = true
				}
				return
			}
		}
		return
	case "assignment_expression", "augmented_assignment_expression", "for_in_statement":
		writeField = "left"
	case "update_expression":
		writeField = "argument"
	case "variable_declarator":
		if _, initializes := node.ChildByFieldName("value"); !initializes {
			return
		}
		writeField = "name"
	default:
		return
	}
	if binding := scope.resolve("require", false); binding != nil && !webCommonJSWrapperRequire(binding) {
		return
	}
	if target, ok := node.ChildByFieldName(writeField); ok {
		m.walkPattern(webUnwrapValue(target), func(name transit.Node) {
			if m.identifier(name) == "require" {
				m.duplicates.requireWritten = true
			}
		})
	}
}

func webCommonJSWrapperRequire(binding *webBinding) bool {
	// A CommonJS file-level var shares the wrapper parameter.
	return binding.fileVar
}

func (d *webDuplicateCollector) finish(ctx context.Context, source string, result *sourceMetrics) error {
	for _, token := range result.duplicateTokens {
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.boundaryEnds[token.end] {
			if result.duplicateBoundaries == nil {
				result.duplicateBoundaries = make(map[int]bool)
			}
			result.duplicateBoundaries[token.start] = true
		}
	}

	if d.loaderUnproved || len(d.requireSources) > 0 && (!d.commonJS || d.requireWritten) {
		result.duplicateLiteralReason = "web_loader_binding_unproved"
	}
	for _, candidate := range d.candidates {
		if err := ctx.Err(); err != nil {
			return err
		}
		start, end := candidate.span.start, candidate.span.end
		if d.requireSources[start] {
			continue
		}
		if start < 0 || end > len(source) || end-start < 2 {
			result.duplicateLiteralReason = "web_literal_encoding_unproved"
			continue
		}

		raw := source[start+1 : end-1]
		if candidate.jsx && (strings.ContainsAny(raw, "\r\n") || candidate.jsxEntities) {
			result.duplicateLiteralReason = "web_literal_encoding_unproved"
			continue
		}
		value, ok := webDuplicateStringValue(raw, candidate.template, candidate.jsx)
		if !ok {
			result.duplicateLiteralReason = "web_literal_encoding_unproved"
			continue
		}
		if value == "" {
			continue
		}
		if len(result.duplicateLiterals) == maxDuplicateLiteralsPerFile {
			result.duplicateLiteralReason = "duplicate_literal_limit"
			break
		}
		result.duplicateLiterals = append(result.duplicateLiterals, duplicateLiteral{span: branchSpan{start, end}, value: value})
	}
	return ctx.Err()
}

func webDuplicateStringValue(raw string, template, jsx bool) (string, bool) {
	// JavaScript compares UTF-16 code units, including escaped lone surrogates.
	var value []byte
	for len(raw) > 0 {
		var character rune
		size := 1
		switch {
		case raw[0] == '\\' && !jsx:
			decoded, consumed, emit, ok := webDuplicateEscape(raw[1:])
			if !ok {
				return "", false
			}
			raw = raw[1+consumed:]
			if emit {
				value = appendWebCodeUnit(value, decoded)
			}
			continue
		case raw[0] == '\r' && template:
			character = '\n'
			if len(raw) > 1 && raw[1] == '\n' {
				size++
			}
		default:
			character, size = utf8.DecodeRuneInString(raw)
			if character == utf8.RuneError && size == 1 {
				return "", false
			}
		}
		value = appendWebCodeUnit(value, character)
		raw = raw[size:]
	}
	return string(value), true
}

func webDuplicateStringLength(value string) int {
	length := 0
	for i := 0; i+1 < len(value); i += 2 {
		length++
		// A surrogate pair represents one code point. Lone surrogates stay distinct in the key.
		if i+3 < len(value) && value[i] >= 0xd8 && value[i] <= 0xdb && value[i+2] >= 0xdc && value[i+2] <= 0xdf {
			i += 2
		}
	}
	return length
}

func appendWebCodeUnit(value []byte, character rune) []byte {
	if character > 0xffff {
		high, low := utf16.EncodeRune(character)
		return append(value, byte(high>>8), byte(high), byte(low>>8), byte(low))
	}
	return append(value, byte(character>>8), byte(character))
}

func webDuplicateEscape(raw string) (character rune, consumed int, emit, ok bool) {
	if raw == "" {
		return 0, 0, false, false
	}
	switch raw[0] {
	case '\r':
		if len(raw) > 1 && raw[1] == '\n' {
			return 0, 2, false, true
		}
		return 0, 1, false, true
	case '\n':
		return 0, 1, false, true
	case 'n':
		return '\n', 1, true, true
	case 'r':
		return '\r', 1, true, true
	case 't':
		return '\t', 1, true, true
	case 'v':
		return '\v', 1, true, true
	case 'b':
		return '\b', 1, true, true
	case 'f':
		return '\f', 1, true, true
	case '0':
		if len(raw) == 1 || raw[1] < '0' || raw[1] > '9' {
			return 0, 1, true, true
		}
		return 0, 0, false, false
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return 0, 0, false, false
	case 'x':
		return webDuplicateHexEscape(raw, 2)
	case 'u':
		if len(raw) > 1 && raw[1] == '{' {
			digits, _, closed := strings.Cut(raw[2:], "}")
			if !closed || digits == "" {
				return 0, 0, false, false
			}
			significant := strings.TrimLeft(digits, "0")
			if significant == "" {
				return 0, len(digits) + 3, true, true
			}
			number, err := strconv.ParseUint(significant, 16, 32)
			return rune(number), len(digits) + 3, true, err == nil && number <= utf8.MaxRune
		}
		return webDuplicateHexEscape(raw, 4)
	default:
		character, size := utf8.DecodeRuneInString(raw)
		return character, size, character != '\u2028' && character != '\u2029', character != utf8.RuneError || size != 1
	}
}

func webDuplicateHexEscape(raw string, digits int) (rune, int, bool, bool) {
	if len(raw) <= digits {
		return 0, 0, false, false
	}
	number, err := strconv.ParseUint(raw[1:1+digits], 16, 16)
	return rune(number), 1 + digits, true, err == nil
}
