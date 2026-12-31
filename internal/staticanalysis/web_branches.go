package staticanalysis

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/xo/transit"
)

type webBranchPath struct {
	scope   *webBranchScope
	ternary transit.Node
	tryBody branchSpan
	dynamic bool
}

type webBranchScope struct {
	outer    *webBranchScope
	bindings map[string]struct{}
}

func (scope *webBranchScope) remember(name string) {
	if scope.bindings == nil {
		scope.bindings = make(map[string]struct{})
	}
	scope.bindings[name] = struct{}{}
}

func (scope *webBranchScope) rememberDeclaration(ctx context.Context, input []byte, node transit.Node) {
	if node.Kind() != "lexical_declaration" && node.Kind() != "variable_declaration" {
		return
	}
	for child := range node.NamedChildren() {
		if child.Kind() != "variable_declarator" {
			continue
		}
		if pattern, ok := child.ChildByFieldName("name"); ok {
			webBoundNames(ctx, input, pattern, scope.remember)
		}
	}
}

func (scope *webBranchScope) has(name string) bool {
	for current := scope; current != nil; current = current.outer {
		if _, ok := current.bindings[name]; ok {
			return true
		}
	}
	return false
}

func webBranchSpan(node transit.Node) branchSpan {
	if node == (transit.Node{}) {
		return branchSpan{}
	}
	return branchSpan{start: node.StartByte(), end: node.EndByte()}
}

func (path webBranchPath) recordIf(ctx context.Context, input []byte, node transit.Node, flow *webFlow) {
	var arms []branchArm
	for current := node; current != (transit.Node{}) && ctx.Err() == nil; {
		var condition transit.Node
		body := current
		if current.Kind() == "if_statement" {
			condition, _ = current.ChildByFieldName("condition")
			body, _ = current.ChildByFieldName("consequence")
		}
		next := webElseBranch(current)
		arm := branchArm{condition: webBranchSpan(condition), body: webBranchSpan(body), empty: webEmptyBranch(ctx, body)}
		if len(arms) == 0 && next == (transit.Node{}) && !arm.empty {
			return
		}
		if condition != (transit.Node{}) {
			arm.stable, _ = path.conditionSafety(ctx, input, condition)
			arm.conditionShape = webBranchShape(ctx, flow.branchShapeBudget, condition)
		}
		if !arm.empty {
			arm.bodyShape = webBranchShape(ctx, flow.branchShapeBudget, body)
		}
		if (condition != (transit.Node{}) && arm.conditionShape == "") || (!arm.empty && arm.bodyShape == "") {
			flow.branches.limited = true
			return
		}
		arms = append(arms, arm)
		current = next
	}
	flow.branches.ifChain(arms)
}

func webElseBranch(node transit.Node) transit.Node {
	if node.Kind() != "if_statement" {
		return transit.Node{}
	}
	alternative, ok := node.ChildByFieldName("alternative")
	if !ok {
		return transit.Node{}
	}
	if alternative.Kind() != "else_clause" {
		return alternative
	}
	for child := range alternative.NamedChildren() {
		if !webTrivia(child.Kind()) {
			return child
		}
	}
	return transit.Node{}
}

func (path webBranchPath) conditionSafety(ctx context.Context, input []byte, node transit.Node) (stable, primitive bool) {
	if ctx.Err() != nil || node == (transit.Node{}) {
		return false, false
	}
	switch node.Kind() {
	case "identifier", "undefined":
		return !path.dynamic && path.scope.has(webIdentifierText(node.Text(input))), false
	case "true", "false", "null", "number", "string":
		return true, true
	case "template_string":
		literal := !webHasDirectChild(node, "template_substitution")
		return literal, literal
	case "parenthesized_expression", "as_expression", "satisfies_expression", "non_null_expression", "type_assertion":
		expression, _ := webChainReceivers(node)
		return path.conditionSafety(ctx, input, expression)
	case "unary_expression":
		operator, ok := node.ChildByFieldName("operator")
		if ok {
			switch operator.Kind() {
			case "!", "typeof", "void":
				argument, _ := node.ChildByFieldName("argument")
				stable, _ := path.conditionSafety(ctx, input, argument)
				return stable, stable
			}
		}
	case "binary_expression":
		operator, ok := node.ChildByFieldName("operator")
		if !ok {
			break
		}
		left, _ := node.ChildByFieldName("left")
		right, _ := node.ChildByFieldName("right")
		leftStable, leftPrimitive := path.conditionSafety(ctx, input, left)
		rightStable, rightPrimitive := path.conditionSafety(ctx, input, right)
		bothStable, bothPrimitive := leftStable && rightStable, leftPrimitive && rightPrimitive
		switch operator.Kind() {
		case "&&", "||", "??":
			return bothStable, bothPrimitive
		case "===", "!==":
			return bothStable, bothStable
		case "==", "!=", "<", "<=", ">", ">=":
			// Coercion can invoke user code unless both operands are proven primitive.
			return bothPrimitive, bothPrimitive
		}
	}
	return false, false
}

func webEmptyBranch(ctx context.Context, node transit.Node) bool {
	if ctx.Err() != nil || node == (transit.Node{}) {
		return false
	}
	switch node.Kind() {
	case "empty_statement", "interface_declaration", "type_alias_declaration", "ambient_declaration":
		return true
	case "statement_block":
		for child := range node.NamedChildren() {
			if !webTrivia(child.Kind()) && !webEmptyBranch(ctx, child) {
				return false
			}
		}
		return true
	}
	return false
}

func webRecordCatch(ctx context.Context, node transit.Node, tryBody branchSpan, evidence *branchEvidence) {
	if body, ok := node.ChildByFieldName("body"); ok && webEmptyBranch(ctx, body) {
		evidence.emptyCatch(branchSpan{start: node.StartByte(), end: body.StartByte()}, webBranchSpan(body), tryBody)
	}
}

func (path *webBranchPath) recordTernary(node transit.Node, source []byte, evidence *branchEvidence) {
	if path.ternary != (transit.Node{}) {
		outerCondition, outerOK := path.ternary.ChildByFieldName("condition")
		innerCondition, innerOK := node.ChildByFieldName("condition")
		outerAlternative, alternativeOK := path.ternary.ChildByFieldName("alternative")
		if outerOK && innerOK && alternativeOK {
			actions := transitTernaryActions(path.ternary, node, func(action transit.Node) transit.Node {
				return webTernaryAction(action, path.ternary, source)
			})
			evidence.nestedTernary(webBranchSpan(outerCondition), webBranchSpan(innerCondition), webBranchSpan(path.ternary), webBranchSpan(node), webBranchSpan(outerAlternative), actions)
		}
	}
	path.ternary = node
}

func webRecordSwitch(ctx context.Context, node transit.Node, flow *webFlow) {
	selector, hasSelector := node.ChildByFieldName("value")
	body, hasBody := node.ChildByFieldName("body")
	if !hasSelector || !hasBody {
		return
	}
	var arms []branchArm
	var firstLabel transit.Node
	for clause := range body.NamedChildren() {
		if ctx.Err() != nil {
			return
		}
		if clause.Kind() != "switch_case" && clause.Kind() != "switch_default" {
			continue
		}
		if firstLabel == (transit.Node{}) {
			firstLabel = clause
		}
		var statements []transit.Node
		for statement := range clause.ChildrenByFieldName("body") {
			if !webTrivia(statement.Kind()) && !webEmptyBranch(ctx, statement) {
				statements = append(statements, statement)
			}
		}
		if len(statements) == 0 {
			continue
		}
		bodyStart := statements[0].StartByte()
		last := statements[len(statements)-1]
		shape := webBranchShape(ctx, flow.branchShapeBudget, statements...)
		if shape == "" {
			flow.branches.limited = true
			return
		}
		arms = append(arms, branchArm{
			condition:    branchSpan{start: firstLabel.StartByte(), end: bodyStart},
			body:         branchSpan{start: bodyStart, end: last.EndByte()},
			bodyShape:    shape,
			fallsThrough: !webSwitchExits(ctx, last),
		})
		firstLabel = transit.Node{}
	}
	if len(arms) != 0 && firstLabel == (transit.Node{}) {
		arms[len(arms)-1].fallsThrough = false
	}
	flow.branches.switchCases(webBranchSpan(selector), arms)
}

func webSwitchExits(ctx context.Context, node transit.Node) bool {
	if ctx.Err() != nil {
		return false
	}
	switch node.Kind() {
	case "break_statement", "continue_statement", "return_statement", "throw_statement":
		return true
	case "statement_block":
		var last transit.Node
		for statement := range node.NamedChildren() {
			if !webTrivia(statement.Kind()) && !webEmptyBranch(ctx, statement) {
				last = statement
			}
		}
		return last != (transit.Node{}) && webSwitchExits(ctx, last)
	case "if_statement":
		consequence, ok := node.ChildByFieldName("consequence")
		alternative := webElseBranch(node)
		return ok && alternative != (transit.Node{}) &&
			webSwitchExits(ctx, consequence) && webSwitchExits(ctx, alternative)
	}
	return false
}

func webBranchShape(ctx context.Context, budget *int, nodes ...transit.Node) string {
	// Automatic semicolon insertion can change statement boundaries without changing leaf tokens.
	digest := sha256.New()
	var walk func(transit.Node) bool
	walk = func(node transit.Node) bool {
		if ctx.Err() != nil || *budget == 0 || node == (transit.Node{}) {
			return false
		}
		*budget--
		kind := node.Kind()
		if webTrivia(kind) {
			return true
		}
		writeMetricHashToken(digest, "open", kind)
		for child := range node.NamedChildren() {
			if !walk(child) {
				return false
			}
		}
		writeMetricHashToken(digest, "close", kind)
		return true
	}
	for _, node := range nodes {
		if !walk(node) {
			return ""
		}
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func webClassBranchBody(node transit.Node) (transit.Node, bool) {
	switch node.Kind() {
	case "class_static_block":
		return node.ChildByFieldName("body")
	case "field_definition", "public_field_definition":
		return node.ChildByFieldName("value")
	}
	return transit.Node{}, false
}

func webComputedBranchName(node transit.Node) (transit.Node, bool) {
	switch node.Kind() {
	case "field_definition":
		name, ok := node.ChildByFieldName("property")
		return name, ok && name.Kind() == "computed_property_name"
	case "public_field_definition", "method_definition":
		name, ok := node.ChildByFieldName("name")
		return name, ok && name.Kind() == "computed_property_name"
	}
	return transit.Node{}, false
}

func webBranchRegion(ctx context.Context, input []byte, body transit.Node, owner, name, kind, parent string, budget *int) treeMetricSite {
	flow := webFlow{branchShapeBudget: budget, region: true}
	path := webFlowPath{functionBindings: make(map[string]struct{}), branch: webBranchPath{scope: &webBranchScope{}}}
	measureWebBranch(ctx, input, body, path, &flow)
	return newBranchRegion(owner, name, kind, parent, webBranchSpan(body), flow.branches)
}
