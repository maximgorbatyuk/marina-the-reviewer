package staticanalysis

import (
	"context"
	"strings"

	"github.com/xo/transit"
)

type rustValueName uint8

const (
	rustUnknownValue rustValueName = iota
	rustUnitValue
	rustOtherValue
	rustUnresolvedValue
)

type rustValueScope struct {
	parent   *rustValueScope
	names    map[string]rustValueName
	wildcard bool
}

func rustName(source string, node transit.Node) string {
	if node == (transit.Node{}) {
		return ""
	}
	return strings.TrimPrefix(rustNodeText(source, node), "r#")
}

func (scope *rustValueScope) lookup(name string) rustValueName {
	for current := scope; current != nil; current = current.parent {
		if value := current.names[name]; value != rustUnknownValue {
			return value
		}
		if current.wildcard {
			return rustUnresolvedValue
		}
	}
	return rustUnknownValue
}

func (scope *rustValueScope) add(name string, value rustValueName) {
	if name == "" || name == "_" {
		return
	}
	if scope.names == nil {
		scope.names = map[string]rustValueName{}
	}
	if previous := scope.names[name]; previous != rustUnknownValue && previous != value {
		value = rustUnresolvedValue
	}
	scope.names[name] = value
}

func rustBlockValueScope(ctx context.Context, source string, node transit.Node, parent *rustValueScope) *rustValueScope {
	scope := rustValueScope{parent: parent}
	conditional := false
	for child := range node.NamedChildren() {
		if ctx.Err() != nil {
			return parent
		}
		kind := child.Kind()
		if rustComment(kind) {
			continue
		}
		if kind == "attribute_item" {
			if attribute := rustFirstNamed(child); attribute != (transit.Node{}) {
				name := rustName(source, rustFirstNamed(attribute))
				conditional = conditional || name == "cfg" || name == "cfg_attr"
			}
			continue
		}
		name, _ := child.ChildByFieldName("name")
		value := rustUnknownValue
		switch kind {
		case "struct_item":
			if body, ok := child.ChildByFieldName("body"); !ok {
				value = rustUnitValue
			} else if body.Kind() == "ordered_field_declaration_list" {
				value = rustUnresolvedValue
			}
		case "function_item":
			value = rustOtherValue
		case "const_item", "static_item":
			value = rustUnresolvedValue
		case "use_declaration":
			if argument, ok := child.ChildByFieldName("argument"); ok {
				scope.addImports(ctx, source, argument, "")
			}
		}
		if value != rustUnknownValue {
			if conditional {
				value = rustUnresolvedValue
			}
			scope.add(rustName(source, name), value)
		}
		conditional = false
	}
	if len(scope.names) == 0 && !scope.wildcard {
		return parent
	}
	return &scope
}

func (scope *rustValueScope) addImports(ctx context.Context, source string, node transit.Node, pathName string) {
	if ctx.Err() != nil {
		return
	}
	switch node.Kind() {
	case "use_as_clause":
		alias, _ := node.ChildByFieldName("alias")
		scope.add(rustName(source, alias), rustUnresolvedValue)
	case "scoped_use_list":
		path, _ := node.ChildByFieldName("path")
		if path != (transit.Node{}) {
			if name, ok := path.ChildByFieldName("name"); ok {
				path = name
			}
		}
		if list, ok := node.ChildByFieldName("list"); ok {
			scope.addImports(ctx, source, list, rustName(source, path))
		}
	case "use_list":
		for item := range node.NamedChildren() {
			scope.addImports(ctx, source, item, pathName)
		}
	case "scoped_identifier":
		if name, ok := node.ChildByFieldName("name"); ok {
			scope.add(rustName(source, name), rustUnresolvedValue)
		}
	case "identifier":
		scope.add(rustName(source, node), rustUnresolvedValue)
	case "self":
		scope.add(pathName, rustUnresolvedValue)
	case "use_wildcard":
		scope.wildcard = true
	}
}
