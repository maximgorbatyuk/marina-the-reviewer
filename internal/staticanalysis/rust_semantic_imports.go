package staticanalysis

import (
	"strings"

	"github.com/xo/transit"
)

type rustSemanticImport struct {
	name, target     string
	span             branchSpan
	visible, gated   bool
	read, inCallable bool
	scope            *rustSemanticScope
}

func (c *rustSemanticAnalysis) indexRustImportTargets(node transit.Node, module string) {
	for child, gated := range rustBranchChildren(c.ctx, c.source, node, false) {
		if c.ctx.Err() != nil || c.left == 0 {
			return
		}
		c.left--
		name, _ := child.ChildByFieldName("name")
		key := rustQualifiedName(module, rustName(c.source, name))
		switch child.Kind() {
		case "mod_item":
			body, ok := child.ChildByFieldName("body")
			if !ok {
				c.external = true
			} else if !gated {
				c.indexRustImportTargets(body, key)
			}
		case "function_item", "struct_item", "enum_item", "union_item", "const_item", "static_item", "trait_item", "type_item":
			_, duplicate := c.known[key]
			kind := child.Kind()
			if duplicate || gated || kind == "trait_item" || kind == "type_item" {
				kind = ""
			} else if _, hasBody := child.ChildByFieldName("body"); kind == "struct_item" && !hasBody {
				kind = "unit_struct"
			}
			c.known[key] = kind
		}
	}
}

func (c *rustSemanticAnalysis) readPatternPath(node transit.Node, frame rustSemanticFrame) {
	if node.Kind() == "identifier" || node.Kind() == "type_identifier" {
		c.readName(rustName(c.source, node), frame, true)
	} else {
		c.visit(node, frame)
	}
}

func (c *rustSemanticAnalysis) readPatternImport(name string, frame rustSemanticFrame) bool {
	for scope := frame.scope; scope != nil; scope = scope.outer {
		if c.left == 0 {
			return false
		}
		c.left--
		if imported := scope.imports[name]; imported != nil {
			target, explicit := rustExplicitSemanticPath(scope.module, imported.target)
			switch c.known[target] {
			case "const_item", "unit_struct":
				imported.read = true
				return !imported.gated
			case "":
				// A bare pattern can denote an imported constant in a dependency we cannot inspect.
				if !imported.read {
					c.file.limitRule(UnusedImport, "rust_import_target_unproven")
				}
				imported.read = true
			}
			if !explicit || imported.gated {
				imported.read = true
			}
			return false
		}
		if scope.hidesLocal(name) {
			break
		}
	}
	return false
}

func (c *rustSemanticAnalysis) declareRustImports(node transit.Node, frame rustSemanticFrame) {
	for child, gated := range rustBranchChildren(c.ctx, c.source, node, frame.conditional) {
		if child.Kind() != "use_declaration" {
			continue
		}
		arg, ok := child.ChildByFieldName("argument")
		if !ok {
			continue
		}
		visible := rustSemanticKind(rustFirstNamed(child)) == "visibility_modifier"
		c.importLeaves(arg, "", frame, gated, visible)
	}
}

func (c *rustSemanticAnalysis) importLeaves(node transit.Node, prefix string, frame rustSemanticFrame, gated, visible bool) {
	if node == (transit.Node{}) || c.ctx.Err() != nil || c.left == 0 {
		return
	}
	c.left--
	if node.Kind() == "scoped_use_list" || node.Kind() == "use_list" {
		if node.Kind() == "scoped_use_list" {
			path, _ := node.ChildByFieldName("path")
			list, _ := node.ChildByFieldName("list")
			c.importLeaves(list, rustQualifiedName(prefix, rustTypeText(c.ctx, c.source, path)), frame, gated, visible)
		} else {
			for child := range node.NamedChildren() {
				c.importLeaves(child, prefix, frame, gated, visible)
			}
		}
		return
	}
	var alias, target string
	switch node.Kind() {
	case "use_as_clause":
		name, _ := node.ChildByFieldName("alias")
		path, _ := node.ChildByFieldName("path")
		alias, target = rustName(c.source, name), rustQualifiedName(prefix, rustTypeText(c.ctx, c.source, path))
	case "self", "identifier", "scoped_identifier":
		target = rustQualifiedName(prefix, rustTypeText(c.ctx, c.source, node))
		if node.Kind() == "self" && prefix != "" {
			target = prefix
		}
		parts := strings.Split(target, "::")
		alias = strings.TrimPrefix(parts[len(parts)-1], "r#")
	case "use_wildcard":
		if !visible {
			c.file.limitRule(UnusedImport, "rust_import_target_unproven")
		}
		return
	}
	if alias == "" || alias == "_" {
		return
	}
	imported := &rustSemanticImport{name: alias, target: target, span: rustBranchSpan(node), visible: visible,
		gated: gated, inCallable: frame.evidence != nil, scope: frame.scope}
	if older := frame.scope.imports[alias]; older != nil {
		older.gated, imported.gated = true, true
	}
	frame.scope.imports[alias] = imported
	c.imports = append(c.imports, imported)
}

func (c *rustSemanticAnalysis) readName(name string, frame rustSemanticFrame, typeName bool) {
	allowLocals := !typeName
	for scope := frame.scope; scope != nil; scope = scope.outer {
		if c.left == 0 {
			return
		}
		c.left--
		if local := scope.locals[name]; allowLocals && local != nil {
			if frame.conditional {
				local.uncertain = true
			} else {
				local.read = true
			}
			return
		}
		if imported := scope.imports[name]; imported != nil {
			imported.read = true
			return
		}
		if allowLocals && scope.hidesLocal(name) {
			return
		}
		allowLocals = allowLocals && !scope.boundary
	}
}

func (c *rustSemanticAnalysis) readQualified(node transit.Node, frame rustSemanticFrame) {
	path, _ := node.ChildByFieldName("path")
	if path == (transit.Node{}) || frame.scope == nil {
		return
	}
	text := rustTypeText(c.ctx, c.source, node)
	if canonical, explicit := rustExplicitSemanticPath(frame.scope.module, text); explicit {
		c.readModuleImport(canonical, nil)
		return
	}
	for path.Kind() == "scoped_identifier" || path.Kind() == "scoped_type_identifier" {
		parent, ok := path.ChildByFieldName("path")
		if !ok {
			break
		}
		path = parent
	}
	if path.Kind() == "generic_type" {
		c.visit(path, frame)
	} else if path.Kind() == "identifier" || path.Kind() == "type_identifier" {
		c.readName(rustName(c.source, path), frame, true)
	}
}

func rustExplicitSemanticPath(module, name string) (string, bool) {
	if absolute, ok := strings.CutPrefix(name, "crate::"); ok {
		return absolute, true
	}
	if local, ok := strings.CutPrefix(name, "self::"); ok {
		return rustQualifiedName(module, local), true
	}
	if !strings.HasPrefix(name, "super::") {
		return "", false
	}
	for strings.HasPrefix(name, "super::") {
		if module == "" {
			return "", false
		}
		module, name = rustEnclosing(module), strings.TrimPrefix(name, "super::")
	}
	return rustQualifiedName(module, name), true
}

func (c *rustSemanticAnalysis) readModuleImport(target string, from *rustSemanticImport) {
	for parent := target; parent != ""; {
		module := rustEnclosing(parent)
		name := strings.TrimPrefix(parent, module)
		name = strings.TrimPrefix(strings.TrimPrefix(name, "::"), "r#")
		if scope := c.modules[module]; scope != nil {
			if binding := scope.imports[name]; binding != nil && binding != from {
				binding.read = true
				return
			}
		}
		parent = module
	}
}

func (c *rustSemanticAnalysis) finishRustImports() {
	for _, imported := range c.imports {
		if c.ctx.Err() != nil {
			return
		}
		if target, explicit := rustExplicitSemanticPath(imported.scope.module, imported.target); explicit {
			c.readModuleImport(target, imported)
		}
	}
	for _, imported := range c.imports {
		if c.ctx.Err() != nil {
			return
		}
		if imported.visible || imported.read {
			continue
		}
		target, explicit := rustExplicitSemanticPath(imported.scope.module, imported.target)
		if imported.gated || !explicit || c.known[target] == "" || c.macro || c.external && !imported.inCallable {
			c.file.limitRule(UnusedImport, "rust_import_target_unproven")
			continue
		}
		c.file.record(UnusedImport, imported.span, imported.scope.module+":"+imported.name+":"+target, "This import of a known local item has no reference in its scope")
	}
}
