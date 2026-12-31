package staticanalysis

import (
	"context"
	"slices"
	"strings"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

type javaMvcEvidence struct {
	span     branchSpan
	position Range
	request  string
	matchers []javaMvcMatcher
}

type javaMvcMatcher struct {
	span     branchSpan
	position Range
}

type javaMvcAPI struct {
	imported map[string]bool
}

const (
	mockMvcType      = "org.springframework.test.web.servlet.MockMvc"
	mockMvcMatchers  = "org.springframework.test.web.servlet.result.MockMvcResultMatchers."
	hamcrestMatchers = "org.hamcrest.Matchers."
	mockitoMatchers  = "org.mockito.Mockito."
)

func javaMvcImports(ctx context.Context, root transit.Node, source []byte) javaMvcAPI {
	api := javaMvcAPI{imported: map[string]bool{}}
	for declaration := range root.NamedChildren() {
		if ctx.Err() != nil {
			break
		}
		if declaration.Kind() != "import_declaration" {
			continue
		}
		target := strings.Join(strings.Fields(declaration.Text(source)), "")
		target = strings.TrimSuffix(strings.TrimPrefix(target, "import"), ";")
		api.imported[target] = true
	}
	return api
}

func (api javaMvcAPI) static(owner, method string) bool {
	return api.imported["static"+owner+method] || api.imported["static"+owner+"*"]
}

func (api javaMvcAPI) prove(ctx context.Context, budget *int, input javaLexicalInput, body, parameters transit.Node,
	chains []transit.Node,
) []javaMvcEvidence {
	if !api.imported[mockMvcType] || !api.static(mockMvcMatchers, "status") || !api.static(mockMvcMatchers, "jsonPath") ||
		!api.static(mockMvcMatchers, "content") || !api.static(hamcrestMatchers, "not") || !api.static(hamcrestMatchers, "containsString") {
		return nil
	}
	var proven []javaMvcEvidence
	for _, chain := range chains {
		if *budget <= 0 || ctx.Err() != nil {
			break
		}
		if evidence := api.chainEvidence(ctx, budget, input, body, parameters, chain); evidence.request != "" {
			proven = append(proven, evidence)
		}
	}
	return proven
}

func (api javaMvcAPI) chainEvidence(ctx context.Context, budget *int, input javaLexicalInput, body, parameters, chain transit.Node) javaMvcEvidence {
	source := input.data
	var status, schema bool
	exclusions := map[string]branchSpan{}
	call := chain
	for javaMvcCall(call, source, "andExpect") {
		if *budget <= 0 || ctx.Err() != nil {
			return javaMvcEvidence{}
		}
		*budget--
		expectation := javaMvcOnlyArgument(call)
		if syntaxNodeKind(expectation) != "method_invocation" {
			return javaMvcEvidence{}
		}
		matcher, _ := expectation.ChildByFieldName("object")
		status = status || javaMvcUnqualifiedCall(matcher, source, "status")
		schema = schema || javaMvcUnqualifiedCall(matcher, source, "jsonPath")
		if negative := javaMvcExclusion(expectation, source); negative != "" {
			exclusions[negative] = javaBranchSpan(expectation)
		}
		call, _ = call.ChildByFieldName("object")
	}
	if !status || !schema || len(exclusions) < 2 || !javaMvcCall(call, source, "perform") {
		return javaMvcEvidence{}
	}
	receiver, _ := call.ChildByFieldName("object")
	if syntaxNodeKind(receiver) != "identifier" {
		return javaMvcEvidence{}
	}
	name := receiver.Text(source)
	if !javaMvcField(ctx, budget, body, parameters, source, name) {
		return javaMvcEvidence{}
	}
	fixture := javaMvcFixture{locals: map[string]*javaMvcValue{}, used: map[*javaMvcValue]bool{}, source: source, ctx: ctx, budget: budget}
	statement, _ := chain.Parent()
	fixture.collect(body, statement, api.static(mockitoMatchers, "when"))
	request := javaMvcOnlyArgument(call)
	fixture.rememberUses(request, fixture.used)
	if request == (transit.Node{}) || *budget <= 0 || fixture.locals[name] != nil {
		return javaMvcEvidence{}
	}
	var matchers []javaMvcMatcher
	for exclusion, span := range exclusions {
		if binding := fixture.locals[exclusion]; binding != nil && fixture.used[binding] && !binding.written {
			matchers = append(matchers, javaMvcMatcher{span: input.originalSpan(span)})
		}
	}
	if len(matchers) < 2 {
		return javaMvcEvidence{}
	}
	slices.SortFunc(matchers, func(a, b javaMvcMatcher) int { return a.span.start - b.span.start })
	return javaMvcEvidence{span: input.originalSpan(javaBranchSpan(chain)),
		request: review.Hash(name + "\x00" + javaSignaturePart(ctx, request, source)), matchers: matchers}
}

func javaMvcCall(node transit.Node, source []byte, method string) bool {
	if syntaxNodeKind(node) != "method_invocation" {
		return false
	}
	name, _ := node.ChildByFieldName("name")
	return syntaxNodeKind(name) == "identifier" && name.Text(source) == method
}

func javaMvcUnqualifiedCall(node transit.Node, source []byte, method string) bool {
	if !javaMvcCall(node, source, method) {
		return false
	}
	_, qualified := node.ChildByFieldName("object")
	return !qualified
}

func javaMvcOnlyArgument(call transit.Node) transit.Node {
	if call == (transit.Node{}) {
		return transit.Node{}
	}
	args, _ := call.ChildByFieldName("arguments")
	if args == (transit.Node{}) {
		return transit.Node{}
	}
	var argument transit.Node
	for child := range args.NamedChildren() {
		if javaComment(child.Kind()) {
			continue
		}
		if argument != (transit.Node{}) {
			return transit.Node{}
		}
		argument = child
	}
	return argument
}

func javaMvcExclusion(expectation transit.Node, source []byte) string {
	if !javaMvcCall(expectation, source, "string") {
		return ""
	}
	content, _ := expectation.ChildByFieldName("object")
	if !javaMvcUnqualifiedCall(content, source, "content") {
		return ""
	}
	negative := javaMvcOnlyArgument(expectation)
	contains := javaMvcOnlyArgument(negative)
	value := javaMvcOnlyArgument(contains)
	if !javaMvcUnqualifiedCall(negative, source, "not") ||
		!javaMvcUnqualifiedCall(contains, source, "containsString") || syntaxNodeKind(value) != "identifier" {
		return ""
	}
	return value.Text(source)
}

func javaMvcField(ctx context.Context, budget *int, body, parameters transit.Node, source []byte, receiver string) bool {
	if parameters != (transit.Node{}) {
		for parameter := range parameters.NamedChildren() {
			if name, ok := parameter.ChildByFieldName("name"); ok && name.Text(source) == receiver {
				return false
			}
		}
	}
	for current, ok := body.Parent(); ok; current, ok = current.Parent() {
		if current.Kind() != "class_body" {
			continue
		}
		mvc := false
		for member := range current.NamedChildren() {
			if *budget <= 0 || ctx.Err() != nil {
				return false
			}
			*budget--
			switch member.Kind() {
			case "method_declaration":
				name, _ := member.ChildByFieldName("name")
				if name != (transit.Node{}) {
					switch name.Text(source) {
					case "status", "jsonPath", "content", "not", "containsString", "when":
						return false
					}
				}
			case "field_declaration":
				typ, _ := member.ChildByFieldName("type")
				for declaration := range member.ChildrenByFieldName("declarator") {
					name, _ := declaration.ChildByFieldName("name")
					if name.Text(source) == receiver {
						mvc = typ != (transit.Node{}) && typ.Text(source) == "MockMvc"
					}
				}
			}
		}
		return mvc
	}
	return false
}

type javaMvcValue struct {
	depends map[*javaMvcValue]bool
	written bool
}

type javaMvcFixture struct {
	locals map[string]*javaMvcValue
	used   map[*javaMvcValue]bool
	source []byte
	ctx    context.Context
	budget *int
}

func (f javaMvcFixture) take() bool {
	*f.budget--
	return *f.budget >= 0 && f.ctx.Err() == nil
}

func (f javaMvcFixture) collect(body, statement transit.Node, mockito bool) {
	var route []transit.Node
	for node, ok := statement, statement != (transit.Node{}); ok && !node.Equal(body); node, ok = node.Parent() {
		if !f.take() {
			return
		}
		route = append(route, node)
	}
	for i := len(route) - 1; i >= 0; i-- {
		target := route[i]
		block, ok := target.Parent()
		if !ok || block.Kind() != "block" {
			continue
		}
		for previous := range block.NamedChildren() {
			if previous.Equal(target) || !f.take() {
				break
			}
			f.rememberWrites(previous)
			switch previous.Kind() {
			case "local_variable_declaration":
				f.declare(previous)
			case "expression_statement":
				if mockito {
					f.rememberStub(previous)
				}
			}
		}
	}
}

func (f javaMvcFixture) declare(statement transit.Node) {
	for declaration := range statement.ChildrenByFieldName("declarator") {
		name, _ := declaration.ChildByFieldName("name")
		value, _ := declaration.ChildByFieldName("value")
		if syntaxNodeKind(name) == "identifier" {
			local := &javaMvcValue{depends: map[*javaMvcValue]bool{}, written: value == (transit.Node{})}
			f.rememberUses(value, local.depends)
			f.locals[name.Text(f.source)] = local
		}
	}
}

func (f javaMvcFixture) rememberStub(statement transit.Node) {
	for expression := range statement.NamedChildren() {
		name, _ := expression.ChildByFieldName("name")
		if syntaxNodeKind(name) != "identifier" {
			continue
		}
		switch name.Text(f.source) {
		case "thenAnswer", "thenReturn", "thenThrow":
			receiver, _ := expression.ChildByFieldName("object")
			if javaMvcUnqualifiedCall(receiver, f.source, "when") {
				arguments, _ := expression.ChildByFieldName("arguments")
				f.rememberUses(arguments, f.used)
			}
		}
	}
}

func (f javaMvcFixture) rememberUses(node transit.Node, used map[*javaMvcValue]bool) {
	f.walk(node, func(current transit.Node) {
		if current.Kind() != "identifier" {
			return
		}
		parent, _ := current.Parent()
		if parent == (transit.Node{}) {
			return
		}
		for _, field := range []string{"name", "field", "type"} {
			if other, ok := parent.ChildByFieldName(field); ok && current.Equal(other) {
				return
			}
		}
		if binding := f.locals[current.Text(f.source)]; binding != nil && !binding.written {
			used[binding] = true
			for dependency := range binding.depends {
				if f.take() {
					used[dependency] = true
				}
			}
		}
	})
}

func (f javaMvcFixture) rememberWrites(node transit.Node) {
	f.walk(node, func(current transit.Node) {
		var target transit.Node
		switch current.Kind() {
		case "assignment_expression":
			target, _ = current.ChildByFieldName("left")
		case "update_expression":
			for child := range current.NamedChildren() {
				target = child
			}
		}
		if syntaxNodeKind(target) == "identifier" {
			if binding := f.locals[target.Text(f.source)]; binding != nil {
				binding.written = true
			}
		}
	})
}

func (f javaMvcFixture) walk(node transit.Node, visit func(transit.Node)) {
	if node == (transit.Node{}) || !f.take() {
		return
	}
	switch node.Kind() {
	case "class_body", "enum_body", "interface_body", "annotation_type_body":
		return
	}
	visit(node)
	for child := range node.NamedChildren() {
		f.walk(child, visit)
		if *f.budget <= 0 || f.ctx.Err() != nil {
			return
		}
	}
}
