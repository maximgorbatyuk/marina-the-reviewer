package staticanalysis

import (
	"fmt"
	"slices"
	"strings"

	"github.com/xo/transit"
)

type javaScenarioRequest struct {
	perform javaLiteralCall
	body    javaLiteralCall
	content transit.Node
	path    string
	outcome int
}

const javaScenarioIdentityAdvice = "Запросы и обе проверки обращения к зависимости должны использовать один тестовый идентификатор. Задайте его локальной переменной и передайте её в тела запросов и проверки."
const javaScenarioIterationAdvice = "Проверка ищет фиксированный образец. Для другого непустого входа она пройдёт, даже если ответ содержит этот вход. Проверяйте отсутствие фактического непустого параметра каждой итерации."
const javaScenarioIterationFragmentAdvice = "Во всех итерациях проверяется один фиксированный фрагмент. Он входит и в другой непустой образец. Добавьте проверку фактического непустого параметра каждой итерации, чтобы проверка новых входов не зависела от совпадения фрагмента."

func (m *javaScenarioMethod) requestScenarios() {
	var requests []javaScenarioRequest
	var checks []javaScenarioMockitoCheck
	for _, node := range m.calls {
		call := m.invocation(node)
		if check, ok := m.mockitoCheck(call); ok {
			checks = append(checks, check)
		}
		if call.name != "andExpect" {
			continue
		}
		if request, ok := m.request(call); ok {
			if request.outcome != 0 {
				requests = append(requests, request)
			}
			m.iterationScenario(call, request)
		}
	}
	m.requestIdentityScenarios(requests, checks)
}

func (m *javaScenarioMethod) request(expect javaLiteralCall) (javaScenarioRequest, bool) {
	chain := m.chain(expect.node)
	if len(chain) < 2 {
		return javaScenarioRequest{}, false
	}
	perform := chain[len(chain)-1]
	if perform.name != "perform" || !javaScenarioSimpleReceiver(m.javaLiteralSyntax, perform.receiver) {
		return javaScenarioRequest{}, false
	}
	parts := m.chain(perform.argument(0))
	if len(parts) < 2 {
		return javaScenarioRequest{}, false
	}
	route := parts[len(parts)-1]
	switch route.name {
	case "post", "put", "patch", "request":
	default:
		return javaScenarioRequest{}, false
	}
	content := javaScenarioNamedCall(parts, "content")
	body := m.invocation(content.argument(0))
	if body.name == "" || body.receiver != (transit.Node{}) && javaLiteralKind(body.receiver) != "this" ||
		len(m.methods[body.name]) != 1 {
		return javaScenarioRequest{}, false
	}
	var outcome int
	thisExpectation := m.invocation(expect.argument(0))
	if m.invocation(thisExpectation.receiver).name == "status" {
		switch thisExpectation.name {
		case "isOk", "isCreated", "isAccepted", "isNoContent", "is2xxSuccessful":
			outcome = 1
		case "isForbidden", "isBadRequest", "isUnauthorized", "isNotFound", "isConflict", "isUnprocessableEntity", "is4xxClientError", "is5xxServerError":
			outcome = -1
		}
	}
	path := strings.Join([]string{m.key(perform.receiver), route.name, m.key(route.args), body.name}, ":")
	return javaScenarioRequest{perform: perform, body: body, content: content.node, path: path, outcome: outcome}, true
}

type javaScenarioMockitoCheck struct {
	call    javaLiteralCall
	target  string
	outcome int
}

func (m *javaScenarioMethod) mockitoCheck(call javaLiteralCall) (javaScenarioMockitoCheck, bool) {
	verify := m.invocation(call.receiver)
	args := javaScenarioChildren(verify.args)
	if verify.name != "verify" || len(args) == 0 || len(args) > 2 ||
		!javaScenarioSimpleReceiver(m.javaLiteralSyntax, args[0]) {
		return javaScenarioMockitoCheck{}, false
	}
	outcome := 1
	if len(args) == 2 {
		if m.invocation(args[1]).name != "never" {
			return javaScenarioMockitoCheck{}, false
		}
		outcome = -1
	}
	return javaScenarioMockitoCheck{call: call, target: m.key(args[0]), outcome: outcome}, true
}

func (m *javaScenarioMethod) requestIdentityScenarios(requests []javaScenarioRequest, checks []javaScenarioMockitoCheck) {
	bodies := map[string]*javaScenarioMethod{}
	for _, reject := range checks {
		if reject.outcome != -1 {
			continue
		}
		for _, accept := range checks {
			if !m.take() {
				return
			}
			if accept.outcome != 1 || accept.target != reject.target ||
				accept.call.name != reject.call.name || accept.call.node.StartByte() <= reject.call.node.EndByte() {
				continue
			}
			m.recordRequestIdentity(requests, reject, accept, bodies)
		}
	}
}

func (m *javaScenarioMethod) recordRequestIdentity(requests []javaScenarioRequest, reject, accept javaScenarioMockitoCheck, bodies map[string]*javaScenarioMethod) {
	rejectArgs, acceptArgs := javaScenarioChildren(reject.call.args), javaScenarioChildren(accept.call.args)
	scope := javaScenarioStatementBlock(reject.call.node)
	if len(rejectArgs) != len(acceptArgs) || !javaScenarioEqual(scope, javaScenarioStatementBlock(accept.call.node)) {
		return
	}
	for i, arg := range rejectArgs {
		value, ok := m.stringValue(arg)
		if !ok || strings.TrimSpace(value) == "" || m.key(reject.call.args) != m.key(accept.call.args) {
			continue
		}
		type requestKey struct {
			path, args string
			slot       int
		}
		matches := map[requestKey]map[int][]transit.Node{}
		for _, request := range requests {
			start := request.perform.node.StartByte()
			if !javaScenarioEqual(scope, javaScenarioStatementBlock(request.perform.node)) ||
				request.outcome < 0 && start >= reject.call.node.StartByte() ||
				request.outcome > 0 && (start <= reject.call.node.EndByte() || start >= accept.call.node.StartByte()) {
				continue
			}
			body, cached := bodies[request.body.name]
			if !cached {
				body, _ = m.method(m.methods[request.body.name][0])
				bodies[request.body.name] = body
			}
			if body == nil {
				continue
			}
			for j, candidate := range javaScenarioChildren(request.body.args) {
				if other, ok := m.stringValue(candidate); !ok || other != value ||
					body.bodyParameter(j) == (transit.Node{}) {
					continue
				}
				key := requestKey{request.path, m.key(request.body.args), j}
				if matches[key] == nil {
					matches[key] = map[int][]transit.Node{}
				}
				matches[key][request.outcome] = append(matches[key][request.outcome], candidate)
			}
		}
		for key, outcomes := range matches {
			if len(outcomes[-1]) == 0 || len(outcomes[1]) == 0 {
				continue
			}
			anchors := append(slices.Clone(outcomes[-1]), outcomes[1]...)
			anchors = append(anchors, arg, acceptArgs[i])
			cause := m.cause("request-identity", reject.call.node) + fmt.Sprintf(":%d:%s:%d", i, key.path, key.slot)
			m.record(cause, javaScenarioIdentityAdvice, 16, anchors, anchors)
		}
	}
}

func javaScenarioStatementBlock(node transit.Node) transit.Node {
	for current := node; current != (transit.Node{}); {
		if current.Kind() == "expression_statement" {
			parent, _ := current.Parent()
			if javaLiteralKind(parent) == "block" {
				return parent
			}
			return transit.Node{}
		}
		current, _ = current.Parent()
	}
	return transit.Node{}
}

func (m *javaScenarioMethod) iterationScenario(expect javaLiteralCall, request javaScenarioRequest) {
	if !m.hasTestAnnotation(m.node, func(name string) bool { return name == "ParameterizedTest" }) ||
		m.literalExclusion(expect) == (transit.Node{}) {
		return
	}
	needle := m.literalExclusion(expect)
	fixed, ok := m.stringValue(needle)
	if !ok || strings.TrimSpace(fixed) == "" {
		return
	}
	params := m.parameters()
	body, ok := m.method(m.methods[request.body.name][0])
	if !ok {
		return
	}
	var message string
	var related []transit.Node
	for slot, arg := range javaScenarioChildren(request.body.args) {
		name := m.text(arg)
		if javaLiteralKind(arg) != "identifier" || m.writes[name] || m.locals[name] != (transit.Node{}) {
			continue
		}
		i := slices.IndexFunc(params, func(p transit.Node) bool {
			return m.field(p, "name") == name && javaScenarioStringType(m.field(p, "type"))
		})
		if i < 0 {
			continue
		}
		transfer := body.bodyParameter(slot)
		if transfer == (transit.Node{}) {
			continue
		}
		values, ok := m.iterationValues(i, len(params))
		if !ok {
			continue
		}
		examples, advice := m.iterationExamples(values, fixed)
		if len(examples) == 0 {
			continue
		}
		if message != "" || m.requestAlreadyTestsInput(expect, request, name) {
			return
		}
		message = advice
		related = append(examples, request.content, transfer)
	}
	if message != "" {
		m.record(m.cause("request-iteration", needle), message, 20, []transit.Node{needle}, related)
	}
}

func (m *javaScenarioMethod) literalExclusion(expect javaLiteralCall) transit.Node {
	response := m.invocation(expect.argument(0))
	if response.name != "string" || m.invocation(response.receiver).name != "content" {
		return transit.Node{}
	}
	inversion := m.invocation(response.argument(0))
	if inversion.name != "not" {
		return transit.Node{}
	}
	match := m.invocation(inversion.argument(0))
	if match.name != "containsString" || len(javaScenarioChildren(match.args)) != 1 {
		return transit.Node{}
	}
	return match.argument(0)
}

func (m *javaScenarioMethod) requestAlreadyTestsInput(expect javaLiteralCall, request javaScenarioRequest, parameter string) bool {
	for _, node := range m.calls {
		if javaScenarioEqual(node, expect.node) {
			continue
		}
		call := m.invocation(node)
		if call.name != "andExpect" || !javaScenarioContains(node, request.perform.node) {
			continue
		}
		arg := m.literalExclusion(call)
		if javaScenarioIdentifier(m.javaLiteralSyntax, arg, parameter) ||
			javaScenarioIdentifier(m.javaLiteralSyntax, m.findLocal(arg), parameter) {
			return true
		}
	}
	return false
}

func (m *javaScenarioMethod) iterationExamples(values []transit.Node, fixed string) ([]transit.Node, string) {
	var baseline, alternate, fragment transit.Node
	for _, node := range values {
		value, ok := m.stringValue(node)
		switch {
		case !ok || strings.TrimSpace(value) == "":
		case value == fixed:
			baseline = node
		case !strings.Contains(value, fixed):
			alternate = node
		default:
			fragment = node
		}
	}
	switch {
	case baseline == (transit.Node{}):
		return nil, ""
	case alternate != (transit.Node{}):
		return []transit.Node{baseline, alternate}, javaScenarioIterationAdvice
	case fragment != (transit.Node{}):
		return []transit.Node{baseline, fragment}, javaScenarioIterationFragmentAdvice
	default:
		return nil, ""
	}
}

func (m *javaScenarioMethod) iterationValues(slot, arity int) ([]transit.Node, bool) {
	var provider transit.Node
	var sourceName string
	for modifier := range m.node.NamedChildren() {
		if modifier.Kind() != "modifiers" {
			continue
		}
		for annotation := range modifier.NamedChildren() {
			name := shortJavaName(m.field(annotation, "name"))
			if name != "MethodSource" && name != "ValueSource" {
				continue
			}
			if provider != (transit.Node{}) {
				return nil, false
			}
			provider, sourceName = annotation, name
		}
	}
	args := javaScenarioChildren(javaScenarioChild(provider, "arguments"))
	if len(args) != 1 {
		return nil, false
	}
	if sourceName == "ValueSource" {
		values := javaScenarioChildren(javaScenarioChild(args[0], "value"))
		if arity != 1 || m.field(args[0], "key") != "strings" || !m.knownIterationValues(values) {
			return nil, false
		}
		return values, true
	}
	name, ok := m.stringValue(args[0])
	if !ok || len(m.methods[name]) != 1 {
		return nil, false
	}
	source := m.methods[name][0]
	if len(javaScenarioChildren(javaScenarioChild(source, "parameters"))) != 0 {
		return nil, false
	}
	stream := m.invocation(m.soleReturn(javaScenarioChild(source, "body")))
	if stream.name == "flatMap" && m.isStreamOf(m.invocation(stream.receiver)) &&
		len(javaScenarioChildren(m.invocation(stream.receiver).args)) > 0 {
		lambda := stream.argument(0)
		if javaLiteralKind(lambda) != "lambda_expression" {
			return nil, false
		}
		stream = m.invocation(javaScenarioChild(lambda, "body"))
	}
	if !m.isStreamOf(stream) {
		return nil, false
	}
	var values []transit.Node
	for _, row := range javaScenarioChildren(stream.args) {
		args := m.invocation(row)
		if args.name != "of" || shortJavaName(m.text(args.receiver)) != "Arguments" ||
			len(javaScenarioChildren(args.args)) != arity {
			return nil, false
		}
		values = append(values, args.argument(slot))
	}
	return values, m.knownIterationValues(values)
}

func (m *javaScenarioMethod) isStreamOf(call javaLiteralCall) bool {
	return call.name == "of" && shortJavaName(m.text(call.receiver)) == "Stream"
}

func (m *javaScenarioMethod) knownIterationValues(values []transit.Node) bool {
	return len(values) > 1 && !slices.ContainsFunc(values, func(n transit.Node) bool {
		_, ok := m.stringValue(n)
		return !ok && javaLiteralKind(n) != "null_literal"
	})
}
