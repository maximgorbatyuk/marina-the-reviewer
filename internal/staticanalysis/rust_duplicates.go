package staticanalysis

import (
	"context"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/xo/transit"
)

func rustDuplicateLiterals(ctx context.Context, root transit.Node, source string) ([]duplicateLiteral, string) {
	var literals []duplicateLiteral
	reason := ""
	macroBindings := rustValueScope{}
	includeBindings := map[string]bool{}
	var visit func(transit.Node)
	visit = func(node transit.Node) {
		if ctx.Err() != nil || reason == "duplicate_literal_limit" {
			return
		}
		kind := node.Kind()
		if rustComment(kind) {
			return
		}
		switch kind {
		case "attribute_item", "inner_attribute_item":
			if rustName(source, rustFirstNamed(rustFirstNamed(node))) == "macro_use" {
				macroBindings.wildcard = true
			}
			return
		case "use_declaration":
			argument, _ := node.ChildByFieldName("argument")
			macroBindings.addImports(ctx, source, argument, "")
			return
		case "mod_item", "extern_crate_declaration":
			name, _ := node.ChildByFieldName("name")
			if alias, ok := node.ChildByFieldName("alias"); ok {
				name = alias
			}
			macroBindings.add(rustName(source, name), rustUnresolvedValue)
		case "macro_definition", "macro_invocation":
			if kind == "macro_definition" {
				name, _ := node.ChildByFieldName("name")
				macroBindings.add(rustName(source, name), rustUnresolvedValue)
			}
			if rustMacroHasString(ctx, node, source) {
				if binding := rustIncludeMacroBinding(ctx, node, source); binding != "" {
					includeBindings[binding] = true
				} else if reason == "" {
					reason = "rust_macro_string_unverified"
				}
			}
			return
		case "string_literal", "raw_string_literal":
			spelling := rustNodeText(source, node)
			// The grammar also uses these node kinds for byte and C strings.
			if !rustTextLiteral(spelling) {
				return
			}
			value, ok := rustStringLiteralValue(spelling)
			if !ok {
				reason = "rust_string_literal_unverified"
				return
			}
			if value == "" {
				return
			}
			if len(literals) == maxDuplicateLiteralsPerFile {
				reason = "duplicate_literal_limit"
				return
			}
			span := branchSpan{start: node.StartByte(), end: node.EndByte()}
			literals = append(literals, duplicateLiteral{span: span, value: value})
			return
		}
		for child := range node.NamedChildren() {
			visit(child)
		}
	}
	visit(root)
	if reason == "" {
		for name := range includeBindings {
			if macroBindings.lookup(name) != rustUnknownValue {
				reason = "rust_macro_string_unverified"
				break
			}
		}
	}
	return literals, reason
}

func rustTextLiteral(spelling string) bool {
	return strings.HasPrefix(spelling, `"`) || strings.HasPrefix(spelling, "r")
}

func rustMacroHasString(ctx context.Context, node transit.Node, source string) bool {
	if ctx.Err() != nil || rustComment(node.Kind()) {
		return false
	}
	if node.Kind() == "string_literal" || node.Kind() == "raw_string_literal" {
		spelling := rustNodeText(source, node)
		if !rustTextLiteral(spelling) {
			return false
		}
		value, known := rustStringLiteralValue(spelling)
		return !known || value != ""
	}
	for child := range node.NamedChildren() {
		if rustMacroHasString(ctx, child, source) {
			return true
		}
	}
	return false
}

func rustIncludeMacroBinding(ctx context.Context, node transit.Node, source string) string {
	macro, ok := node.ChildByFieldName("macro")
	if !ok {
		return ""
	}
	path := strings.TrimPrefix(rustTypeText(ctx, source, macro), "::")
	scope, name, qualified := strings.Cut(path, "::")
	if !qualified {
		name = scope
	}
	switch name {
	case "include", "include_str", "include_bytes":
		if !qualified || scope == "core" || scope == "std" {
			return scope
		}
	}
	return ""
}

func rustStringLiteralValue(spelling string) (string, bool) {
	if !utf8.ValidString(spelling) {
		return "", false
	}
	spelling = strings.ReplaceAll(spelling, "\r\n", "\n")
	if strings.ContainsRune(spelling, '\r') {
		return "", false
	}
	if opening, raw := strings.CutPrefix(spelling, "r"); raw {
		hashes, content, ok := strings.Cut(opening, `"`)
		if !ok || len(hashes) > 255 || strings.Trim(hashes, "#") != "" {
			return "", false
		}
		value, closed := strings.CutSuffix(content, `"`+hashes)
		if !closed {
			return "", false
		}
		return value, true
	}
	content, quoted := strings.CutPrefix(spelling, `"`)
	if !quoted {
		return "", false
	}
	content, quoted = strings.CutSuffix(content, `"`)
	if !quoted {
		return "", false
	}
	if !strings.ContainsRune(content, '\\') {
		return content, true
	}
	var value strings.Builder
	value.Grow(len(content))
	for {
		plain, escape, found := strings.Cut(content, `\`)
		value.WriteString(plain)
		if !found {
			return value.String(), true
		}
		if escape == "" {
			return "", false
		}
		content = escape[1:]
		switch escape[0] {
		case '\\', '"', '\'':
			value.WriteByte(escape[0])
		case 'n':
			value.WriteByte('\n')
		case 'r':
			value.WriteByte('\r')
		case 't':
			value.WriteByte('\t')
		case '0':
			value.WriteByte(0)
		case '\n':
			content = strings.TrimLeft(content, " \t\n")
		case 'x':
			if len(content) < 2 {
				return "", false
			}
			parsed, err := strconv.ParseUint(content[:2], 16, 7)
			if err != nil {
				return "", false
			}
			value.WriteByte(byte(parsed))
			content = content[2:]
		case 'u':
			inside, opened := strings.CutPrefix(content, "{")
			digits, rest, closed := strings.Cut(inside, "}")
			if !opened || !closed || strings.HasPrefix(digits, "_") {
				return "", false
			}
			digits = strings.ReplaceAll(digits, "_", "")
			parsed, err := strconv.ParseUint(digits, 16, 32)
			if err != nil || len(digits) > 6 || !utf8.ValidRune(rune(parsed)) {
				return "", false
			}
			value.WriteRune(rune(parsed))
			content = rest
		default:
			return "", false
		}
	}
}
