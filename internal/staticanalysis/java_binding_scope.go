package staticanalysis

func (s *managedScanner[N]) enterJavaType(node N, kind string, outer *managedScope, inheritedUnknown bool) *managedScope {
	scope := &managedScope{parent: outer}
	switch kind {
	case "class_declaration", "enum_declaration", "record_declaration":
		scope.captureUncertain = s.syntax.kind(s.syntax.field(node, "superclass")) != "" ||
			s.syntax.kind(s.syntax.field(node, "interfaces")) != ""
	case "class_body", "enum_body", "enum_body_declarations", "interface_body", "annotation_type_body":
		scope.captureUncertain = inheritedUnknown
		scope.values = map[string]*managedBinding{}
		scope.javaMethods = map[string]bool{}
		for field := range s.syntax.named(node) {
			switch s.syntax.kind(field) {
			case "method_declaration":
				scope.javaMethods[s.identifier(s.syntax.field(field, "name"))] = true
			case "field_declaration", "constant_declaration":
				for declarator := range s.syntax.named(field) {
					if s.syntax.kind(declarator) == "variable_declarator" {
						name := s.identifier(s.syntax.field(declarator, "name"))
						if name != "" {
							scope.values[name] = &managedBinding{unknown: true}
						}
					}
				}
			}
		}
	}
	return scope
}

func (s *managedScanner[N]) recordJavaStaticUse(scope *managedScope, name string, call bool) {
	if name == "" {
		return
	}
	for frame := scope; frame != nil; frame = frame.parent {
		if call && frame.javaMethods[name] || !call && frame.values[name] != nil {
			return
		}
		if frame.captureUncertain {
			s.javaStaticUnproved[name] = true
			return
		}
	}
	s.javaStaticUses[name] = true
}

func (s *managedScanner[N]) readBinding(scope *managedScope, name string) *managedBinding {
	uncertain := false
	for frame := scope; frame != nil; frame = frame.parent {
		if binding := frame.values[name]; binding != nil {
			if uncertain && binding.local && binding.owner != nil {
				if !binding.read {
					binding.unknown = true
					binding.captureUncertain = true
				}
				return nil
			}
			return binding
		}
		uncertain = uncertain || frame.captureUncertain
	}
	return nil
}

func (s *managedScanner[N]) javaPatternChildScope(
	node, child N, kind string, fields managedNodeFields[N], scope *managedScope, owner *managedCallable,
) *managedScope {
	if owner == nil {
		return scope
	}
	var names []N
	switch kind {
	case "if_statement", "ternary_expression", "while_statement", "for_statement":
		switch {
		case s.same(child, fields.consequence), (kind == "while_statement" || kind == "for_statement") && s.same(child, fields.body),
			kind == "for_statement" && s.same(child, s.syntax.field(node, "update")):
			names = s.javaPatternsWhen(fields.condition, true, 0)
		case s.same(child, fields.alternative):
			names = s.javaPatternsWhen(fields.condition, false, 0)
		}
	case "binary_expression":
		if s.same(child, s.syntax.field(node, "right")) {
			switch s.syntax.kind(s.syntax.field(node, "operator")) {
			case "&&":
				names = s.javaPatternsWhen(s.syntax.field(node, "left"), true, 0)
			case "||":
				names = s.javaPatternsWhen(s.syntax.field(node, "left"), false, 0)
			}
		}
	}
	if len(names) != 0 {
		scope = &managedScope{parent: scope, key: scope.key}
		s.bindJavaPatterns(scope, owner, names)
	}
	return scope
}

func (s *managedScanner[N]) javaPatternsWhen(node N, result bool, depth int) []N {
	if s.remaining <= 0 || depth > maxTreeDepth || s.ctx.Err() != nil {
		return nil
	}
	s.remaining--
	switch s.syntax.kind(node) {
	case "instanceof_expression":
		if name := s.syntax.field(node, "name"); result && s.syntax.kind(name) == "identifier" {
			return []N{name}
		}
		if result {
			return s.javaPatternNames(s.syntax.field(node, "pattern"), depth+1)
		}
	case "parenthesized_expression":
		for child := range s.syntax.named(node) {
			if !javaComment(s.syntax.kind(child)) {
				return s.javaPatternsWhen(child, result, depth+1)
			}
		}
	case "unary_expression":
		if s.syntax.kind(s.syntax.field(node, "operator")) == "!" {
			return s.javaPatternsWhen(s.syntax.field(node, "operand"), !result, depth+1)
		}
	case "binary_expression":
		operator := s.syntax.kind(s.syntax.field(node, "operator"))
		if operator == "&&" && result || operator == "||" && !result {
			left := s.javaPatternsWhen(s.syntax.field(node, "left"), result, depth+1)
			right := s.javaPatternsWhen(s.syntax.field(node, "right"), result, depth+1)
			return append(left, right...)
		}
	}
	return nil
}

func (s *managedScanner[N]) javaPatternNames(node N, depth int) []N {
	if s.remaining <= 0 || depth > maxTreeDepth || s.ctx.Err() != nil {
		return nil
	}
	s.remaining--
	var names []N
	switch s.syntax.kind(node) {
	case "type_pattern", "record_pattern_component":
		for child := range s.syntax.named(node) {
			if s.syntax.kind(child) == "identifier" {
				names = append(names, child)
			}
		}
	case "pattern", "record_pattern", "record_pattern_body":
		for child := range s.syntax.named(node) {
			names = append(names, s.javaPatternNames(child, depth+1)...)
		}
	}
	return names
}

func (s *managedScanner[N]) noteJavaPattern(node N, kind string, owner *managedCallable) {
	if owner == nil {
		return
	}
	var names []N
	if kind == "instanceof_expression" {
		if name := s.syntax.field(node, "name"); s.syntax.kind(name) == "identifier" {
			names = append(names, name)
		}
	} else {
		names = s.javaPatternNames(node, 0)
	}
	for _, name := range names {
		if spelling := s.identifier(name); spelling == "" || spelling == "_" {
			continue
		}
		if s.javaPatternOwners == nil {
			s.javaPatternOwners = map[int]*managedCallable{}
		}
		s.javaPatternOwners[s.syntax.span(name).start] = owner
	}
}

func (s *managedScanner[N]) javaSwitchPatternScope(node N, scope *managedScope, owner *managedCallable) *managedScope {
	if owner == nil {
		return scope
	}
	var labels int
	var names []N
	for child := range s.syntax.named(node) {
		if s.syntax.kind(child) != "switch_label" {
			break
		}
		labels++
		for part := range s.syntax.named(child) {
			if s.syntax.kind(part) == "pattern" {
				names = append(names, s.javaPatternNames(part, 0)...)
			}
		}
	}
	if len(names) == 0 {
		return scope
	}
	if labels != 1 {
		owner.evidence.limitRule(UnusedVariable, "java_switch_pattern_scope_unresolved")
		return scope
	}
	scope = &managedScope{parent: scope, key: scope.key}
	s.bindJavaPatterns(scope, owner, names)
	return scope
}

func (s *managedScanner[N]) bindJavaPatterns(scope *managedScope, owner *managedCallable, names []N) {
	if len(names) == 0 {
		return
	}
	if s.javaPatterns == nil {
		s.javaPatterns = map[int]*managedBinding{}
	}
	for _, name := range names {
		spelling, at := s.identifier(name), s.syntax.span(name).start
		if spelling == "" || spelling == "_" {
			continue
		}
		if binding := s.javaPatterns[at]; binding != nil {
			if scope.values == nil {
				scope.values = map[string]*managedBinding{}
			}
			scope.values[spelling] = binding
		} else {
			s.bind(scope, name, owner, managedWalk{isLocal: true}, false)
			s.javaPatterns[at] = scope.values[spelling]
		}
	}
}
