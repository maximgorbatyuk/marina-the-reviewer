package staticanalysis

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/xo/transit"
	"github.com/xo/transit/grammars/javascript"
)

func webLiteralConfig(ctx context.Context, content string) json.RawMessage {
	source := []byte(content)
	tree, _, err := parseTransitTree(ctx, javascript.Language(), source)
	if tree == nil || err != nil {
		return nil
	}
	defer tree.Close()
	statements := webExpressionChildren(tree.RootNode())
	if len(statements) != 1 {
		return nil
	}
	statement := statements[0]
	var object transit.Node
	switch statement.Kind() {
	case "export_statement":
		if webHasDirectChild(statement, "default") {
			object, _ = statement.ChildByFieldName("value")
		}
	case "expression_statement":
		values := webExpressionChildren(statement)
		if len(values) != 1 || values[0].Kind() != "assignment_expression" {
			return nil
		}
		left, ok := values[0].ChildByFieldName("left")
		if ok && left.Kind() == "member_expression" && left.Text(source) == "module.exports" {
			object, _ = values[0].ChildByFieldName("right")
		}
	}
	if syntaxNodeKind(object) != "object" {
		return nil
	}
	literal, ok := webReadConfigLiteral(ctx, object, source, 0)
	if !ok {
		return nil
	}
	raw, err := json.Marshal(literal)
	if err != nil {
		return nil
	}
	return raw
}

func webReadConfigLiteral(ctx context.Context, node transit.Node, source []byte, depth int) (any, bool) {
	if depth > 24 || ctx.Err() != nil {
		return nil, false
	}
	switch syntaxNodeKind(node) {
	case "object":
		object := map[string]any{}
		for _, pair := range webExpressionChildren(node) {
			if pair.Kind() != "pair" {
				return nil, false
			}
			key, _ := pair.ChildByFieldName("key")
			value, _ := pair.ChildByFieldName("value")
			var name string
			switch syntaxNodeKind(key) {
			case "property_identifier":
				name = webIdentifierText(key.Text(source))
			case "string":
				name, _ = webConfigString(key.Text(source))
			}
			if name == "" || name == "__proto__" {
				return nil, false
			}
			if _, duplicate := object[name]; duplicate {
				return nil, false
			}
			literal, ok := webReadConfigLiteral(ctx, value, source, depth+1)
			if !ok {
				return nil, false
			}
			object[name] = literal
		}
		return object, true
	case "array":
		items := []any{}
		wantValue := true
		for child := range node.Children() {
			switch child.Kind() {
			case "[", "]", "comment":
				continue
			case ",":
				if wantValue {
					return nil, false
				}
				wantValue = true
			default:
				literal, ok := webReadConfigLiteral(ctx, child, source, depth+1)
				if !ok {
					return nil, false
				}
				items = append(items, literal)
				wantValue = false
			}
		}
		return items, true
	case "string":
		return webConfigString(node.Text(source))
	case "true", "false":
		return node.Kind() == "true", true
	case "null":
		return nil, true
	}
	return nil, false
}

func webConfigString(raw string) (string, bool) {
	if len(raw) < 2 || strings.ContainsRune(raw, '\\') {
		return "", false
	}
	return raw[1 : len(raw)-1], true
}
