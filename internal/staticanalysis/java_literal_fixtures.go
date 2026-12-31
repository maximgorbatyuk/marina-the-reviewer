package staticanalysis

import (
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/xo/transit"
)

type javaScenarioCheck struct {
	method      *javaScenarioMethod
	call        javaLiteralCall
	observation string
	receiver    transit.Node
	log         bool
	markers     []javaFixtureMarker
}

type javaFixtureMarker struct {
	value   string
	anchor  transit.Node
	sources []transit.Node
	origins javaFixtureOrigin
}

type javaFixtureOrigin uint8

const (
	javaFixtureException javaFixtureOrigin = 1 << iota
	javaFixtureResponse
)

const (
	javaFixtureMessageAdvice         = "Задайте каждый маркер в локальной переменной и используйте его во входной фикстуре и в проверке сообщения исключения. Тогда при изменении входа проверка продолжит искать то же значение."
	javaFixtureInputAndLogAdvice     = "Входная фикстура содержит маркеры, отсутствие которых тест проверяет в сообщении исключения и в журнале. Задайте каждый маркер один раз и используйте его во входной фикстуре и обеих проверках."
	javaFixtureExceptionAndLogAdvice = "Маркер входит в строку, передаваемую при создании тестового исключения. Задайте каждый маркер один раз и используйте его в тексте исключения и в проверке отсутствия маркера в журнале этого теста."
	javaFixtureLogAdvice             = "Задайте каждый маркер один раз и используйте его во входной фикстуре и в проверке его отсутствия в журнале."
	javaFixtureSeriesAdvice          = "Эти сценарии используют одни и те же тестовые маркеры и проверяют их отсутствие в журнале. Задайте каждый маркер отдельно в общей фикстуре и используйте эти значения в общей проверке журнала."
	javaFixtureSeriesExceptionAdvice = "В нескольких сценариях одни и те же маркеры встроены в тела тестовых ответов и в строки исключений. Задайте каждый маркер отдельно в общей фикстуре и используйте эти значения в общей проверке их отсутствия в журнале."
)

func (m *javaScenarioMethod) fixtureChecks() []javaScenarioCheck {
	var checks []javaScenarioCheck
	for _, node := range m.calls {
		exclusion := m.invocation(node)
		if exclusion.name != "doesNotContain" {
			continue
		}
		chain := m.chain(exclusion.receiver)
		if len(chain) == 0 || chain[len(chain)-1].name != "assertThat" {
			continue
		}
		root := chain[len(chain)-1]
		observed := m.invocation(root.argument(0))
		if observed.name != "getFormattedMessage" && observed.name != "getMessage" {
			continue
		}
		log := observed.name == "getFormattedMessage"
		origin := m.findLocal(observed.receiver)
		identity := observed.receiver
		if origin != (transit.Node{}) {
			identity = origin
		}
		check := javaScenarioCheck{method: m, call: exclusion, receiver: observed.receiver, log: log, observation: m.key(identity)}
		for _, arg := range javaScenarioChildren(exclusion.args) {
			if val, ok := m.stringValue(arg); ok && javaFixtureDistinctMarker(val) {
				marker := javaFixtureMarker{value: val, anchor: arg}
				if !log {
					marker.sources = m.matchingFixtureNodes(origin, val)
				}
				check.markers = append(check.markers, marker)
			}
		}
		if len(check.markers) > 0 {
			checks = append(checks, check)
		}
	}
	for i := range checks {
		check := &checks[i]
		if !check.log {
			continue
		}
		targets := m.logTargets(check.receiver, check.call.node)
		if len(targets) == 0 {
			continue
		}
		for j := range check.markers {
			marker := &check.markers[j]
			marker.sources, marker.origins = m.logFixtureSources(check.call.node, marker.value, targets)
			for _, direct := range checks {
				if direct.log {
					continue
				}
				origin := javaUnwrapValue(m.findLocal(direct.receiver))
				call := m.invocation(origin)
				if call.name == "" || !m.logReceiverMatches(targets, call.receiver) ||
					origin.EndByte() >= check.call.node.StartByte() {
					continue
				}
				for _, other := range direct.markers {
					if other.value == marker.value {
						marker.sources = append(marker.sources, other.sources...)
					}
				}
			}
		}
	}
	return checks
}

func javaFixtureDistinctMarker(value string) bool {
	// Numeric examples alone do not establish a shared fixture for exclusion checks.
	return strings.TrimSpace(value) != "" &&
		(strings.ContainsFunc(value, unicode.IsLetter) || !strings.ContainsFunc(value, unicode.IsDigit))
}

func (m *javaScenarioMethod) matchingFixtureNodes(node transit.Node, marker string) []transit.Node {
	var matches []transit.Node
	m.walk(node, func(n transit.Node) bool {
		switch n.Kind() {
		case "method_declaration", "class_body", "lambda_expression":
			return false
		case "string_literal":
			if value, ok := m.stringValue(n); ok && javaFixtureContains(value, marker) {
				matches = append(matches, n)
			}
			return false
		case "identifier":
			if field := m.immutableField(n); field != (transit.Node{}) {
				if value, ok := m.stringValue(field); ok && javaFixtureContains(value, marker) {
					matches = append(matches, field)
				}
			}
		}
		return true
	})
	return matches
}

func javaFixtureContains(value, marker string) bool {
	// Preserve token boundaries so a coincidental substring does not link independent fixtures.
	boundary := func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '_' && r != '-'
	}
	for start := 0; start < len(value); {
		index := strings.Index(value[start:], marker)
		if index < 0 {
			return false
		}
		index += start
		end := index + len(marker)
		prev, _ := utf8.DecodeLastRuneInString(value[:index])
		next, _ := utf8.DecodeRuneInString(value[end:])
		if boundary(prev) && boundary(next) {
			return true
		}
		start = index + len(marker)
	}
	return false
}

func (m *javaScenarioMethod) logFixtureSources(before transit.Node, marker string, targets []string) ([]transit.Node, javaFixtureOrigin) {
	var sources []transit.Node
	for _, n := range m.constructions {
		if !m.take() {
			return nil, 0
		}
		if n.EndByte() >= before.StartByte() || !m.isSuppliedException(n, before, targets) {
			continue
		}
		sources = append(sources, m.matchingFixtureNodes(javaScenarioChild(n, "arguments"), marker)...)
	}
	var origins javaFixtureOrigin
	if len(sources) != 0 {
		origins |= javaFixtureException
	}
	exceptionSources := len(sources)
	for _, node := range m.calls {
		if node.EndByte() >= before.StartByte() {
			continue
		}
		call := m.invocation(node)
		if call.name == "body" && javaScenarioNamedCall(m.chain(call.receiver), "builder").name != "" &&
			m.callbackFixtureUsed(call.node, before, targets) {
			sources = append(sources, m.matchingFixtureNodes(call.args, marker)...)
		}
	}
	if len(sources) > exceptionSources {
		origins |= javaFixtureResponse
	}
	return sources, origins
}

func (m *javaScenarioMethod) isSuppliedException(n, before transit.Node, targets []string) bool {
	// Java exception constructors can expose payload through type-specific parameters as well as the message.
	name := m.field(n, "type")
	if !strings.HasSuffix(name, "Exception") && !strings.HasSuffix(name, "Error") && name != "Throwable" {
		return false
	}
	parent, _ := n.Parent()
	if javaLiteralKind(parent) == "argument_list" {
		if m.fixtureStub(parent, before, transit.Node{}, targets) {
			return true
		}
		return m.sharedExceptionFixture(n) && m.fixtureStubExercised(parent, before, targets)
	}
	if javaLiteralKind(parent) == "throw_statement" {
		return m.callbackFixtureUsed(n, before, targets)
	}
	if javaLiteralKind(parent) != "variable_declarator" {
		return false
	}
	name = m.field(parent, "name")
	for _, other := range m.calls {
		call := m.invocation(other)
		if call.name == "thenThrow" && other.EndByte() < before.StartByte() &&
			javaScenarioIdentifier(m.javaLiteralSyntax, call.argument(0), name) &&
			javaScenarioEqual(m.findLocal(call.argument(0)), n) && m.fixtureStub(call.args, before, n, targets) {
			return true
		}
	}
	return false
}

func (m *javaScenarioMethod) sharedExceptionFixture(n transit.Node) bool {
	return slices.ContainsFunc(javaScenarioChildren(javaScenarioChild(n, "arguments")), func(arg transit.Node) bool {
		return m.immutableField(arg) != (transit.Node{})
	})
}

func (m *javaScenarioMethod) stubParts(args transit.Node) (javaLiteralCall, javaLiteralCall) {
	node, _ := args.Parent()
	then := m.invocation(node)
	if then.name != "thenThrow" {
		return javaLiteralCall{}, javaLiteralCall{}
	}
	when := javaScenarioNamedCall(m.chain(then.receiver), "when")
	return then, m.invocation(when.argument(0))
}

func (m *javaScenarioMethod) fixtureStub(args, before, fixture transit.Node, targets []string) bool {
	then, dependency := m.stubParts(args)
	if dependency.name == "" {
		return false
	}
	for _, node := range m.calls {
		if node.StartByte() < then.node.EndByte() || node.EndByte() >= before.StartByte() {
			continue
		}
		call := m.invocation(node)
		if call.name == "isSameAs" && javaScenarioEqual(m.findLocal(call.argument(0)), fixture) &&
			m.capturedThrow(call, targets) {
			return true
		}
		if call.name != dependency.name || m.key(call.args) == "" || m.key(call.args) != m.key(dependency.args) ||
			m.key(call.receiver) == m.key(dependency.receiver) {
			continue
		}
		parent, _ := node.Parent()
		if javaLiteralKind(parent) == "expression_statement" && m.logReceiverMatches(targets, call.receiver) {
			return true
		}
	}
	return false
}

func (m *javaScenarioMethod) capturedThrow(check javaLiteralCall, targets []string) bool {
	assertion := javaScenarioNamedCall(m.chain(check.receiver), "assertThatThrownBy")
	callback := assertion.argument(0)
	if javaLiteralKind(callback) != "lambda_expression" {
		return false
	}
	call := m.invocation(javaScenarioChild(callback, "body"))
	return call.name != "" && m.logReceiverMatches(targets, call.receiver)
}

func (m *javaScenarioMethod) fixtureStubExercised(args, before transit.Node, targets []string) bool {
	then, dependency := m.stubParts(args)
	if dependency.name == "" {
		return false
	}
	for _, node := range m.calls {
		if node.StartByte() < then.node.EndByte() || node.EndByte() >= before.StartByte() {
			continue
		}
		call := m.invocation(node)
		parent, _ := node.Parent()
		receiver := call.receiver
		if origin := m.findLocal(receiver); origin != (transit.Node{}) {
			receiver = origin
		}
		if javaLiteralKind(parent) == "expression_statement" && m.logReceiverMatches(targets, call.receiver) &&
			m.factoryReceives(m.invocation(receiver), dependency.receiver, true) {
			return true
		}
	}
	return false
}

func (m *javaScenarioMethod) callbackFixtureUsed(node, before transit.Node, targets []string) bool {
	var local transit.Node
	insideCallback := false
	for current := node; current != (transit.Node{}) && !current.Equal(m.body); {
		switch current.Kind() {
		case "lambda_expression", "class_body":
			insideCallback = true
		case "variable_declarator":
			if insideCallback {
				local = current
			}
		}
		current, _ = current.Parent()
		if local != (transit.Node{}) {
			break
		}
	}
	if local == (transit.Node{}) {
		return false
	}
	name := m.field(local, "name")
	for _, node := range m.calls {
		if node.StartByte() < local.EndByte() || node.EndByte() >= before.StartByte() {
			continue
		}
		call := m.invocation(node)
		parent, _ := node.Parent()
		consumed := m.invocation(parent)
		if !javaScenarioEqual(consumed.receiver, node) || !m.logReceiverMatches(targets, node) {
			continue
		}
		for _, arg := range javaScenarioChildren(call.args) {
			if javaScenarioIdentifier(m.javaLiteralSyntax, arg, name) &&
				javaScenarioEqual(m.findLocal(arg), javaScenarioChild(local, "value")) &&
				m.factoryReceives(call, arg, false) {
				return true
			}
		}
	}
	return false
}

func (m *javaScenarioMethod) factoryReceives(call javaLiteralCall, input transit.Node, allowField bool) bool {
	members := m.methods[call.name]
	if javaLiteralKind(input) != "identifier" || len(members) != 1 ||
		call.receiver != (transit.Node{}) && javaLiteralKind(call.receiver) != "this" {
		return false
	}
	args := javaScenarioChildren(call.args)
	params := javaScenarioChildren(javaScenarioChild(members[0], "parameters"))
	if len(args) != len(params) {
		return false
	}
	value := m.soleReturn(javaScenarioChild(members[0], "body"))
	name := m.text(input)
	for i, arg := range args {
		if javaScenarioIdentifier(m.javaLiteralSyntax, arg, name) &&
			m.constructorReceives(value, m.field(params[i], "name")) {
			return true
		}
	}
	return allowField && m.locals[name] == (transit.Node{}) &&
		!slices.ContainsFunc(params, func(p transit.Node) bool { return m.field(p, "name") == name }) &&
		m.constructorReceives(value, name)
}

func (m *javaScenarioMethod) constructorReceives(node transit.Node, name string) bool {
	if javaLiteralKind(node) != "object_creation_expression" || !m.take() {
		return false
	}
	return slices.ContainsFunc(javaScenarioChildren(javaScenarioChild(node, "arguments")), func(arg transit.Node) bool {
		return javaScenarioIdentifier(m.javaLiteralSyntax, arg, name) || m.constructorReceives(arg, name)
	})
}

type javaFixtureSeries struct {
	field       transit.Node
	observation string
}

func (c *javaScenarioClass) recordFixtureChecks(checks []javaScenarioCheck) {
	fieldStarts := map[int]bool{}
	for _, field := range c.fields {
		fieldStarts[field.StartByte()] = true
	}
	series := map[javaFixtureSeries]map[int]bool{}
	for i, check := range checks {
		if !check.log || check.observation == "" {
			continue
		}
		for _, marker := range check.markers {
			for _, source := range marker.sources {
				if !fieldStarts[source.StartByte()] {
					continue
				}
				key := javaFixtureSeries{field: source, observation: check.observation}
				if series[key] == nil {
					series[key] = map[int]bool{}
				}
				series[key][i] = true
			}
		}
	}
	for key, members := range series {
		values, methods := map[string]bool{}, map[int]bool{}
		for i := range members {
			methods[checks[i].method.node.StartByte()] = true
			for _, marker := range checks[i].markers {
				if slices.ContainsFunc(marker.sources, func(node transit.Node) bool { return node.Equal(key.field) }) {
					values[marker.value] = true
				}
			}
		}
		if len(methods) < 2 || len(values) < 2 {
			continue
		}
		var anchors, related []transit.Node
		var origins javaFixtureOrigin
		for i, check := range checks {
			if check.observation != key.observation || !check.log {
				continue
			}
			linked := slices.DeleteFunc(slices.Clone(check.markers), func(marker javaFixtureMarker) bool {
				return !values[marker.value] || len(marker.sources) == 0
			})
			if !members[i] && len(linked) < 2 {
				continue
			}
			for _, marker := range linked {
				anchors = append(anchors, marker.anchor)
				related = append(related, marker.sources...)
				origins |= marker.origins
			}
		}
		cause := fmt.Sprintf("fixture-series:%d:%s", c.span(key.field).start, key.observation)
		advice := javaFixtureSeriesAdvice
		if origins == javaFixtureException|javaFixtureResponse {
			advice = javaFixtureSeriesExceptionAdvice
		}
		c.record(cause, advice, 18, anchors, append(related, anchors...))
	}
	for _, check := range checks {
		for _, marker := range check.markers {
			if len(marker.sources) == 0 || c.fixtureAlreadyCovered(marker.anchor) {
				continue
			}
			c.recordLocalFixture(checks, check.method, marker)
		}
	}
}

func (c *javaScenarioClass) recordLocalFixture(checks []javaScenarioCheck, method *javaScenarioMethod, marker javaFixtureMarker) {
	var anchors, related []transit.Node
	var messageCheck, logCheck bool
	var origins javaFixtureOrigin
	for _, check := range checks {
		if check.method != method {
			continue
		}
		for _, other := range check.markers {
			if c.fixtureAlreadyCovered(other.anchor) || !javaFixtureSourcesOverlap(marker.sources, other.sources) {
				continue
			}
			anchors = append(anchors, other.anchor)
			related = append(related, other.sources...)
			messageCheck = messageCheck || !check.log
			logCheck = logCheck || check.log
			origins |= other.origins
		}
	}
	advice := javaFixtureMessageAdvice
	switch {
	case messageCheck && logCheck:
		advice = javaFixtureInputAndLogAdvice
	case logCheck && origins&javaFixtureException != 0:
		advice = javaFixtureExceptionAndLogAdvice
	case logCheck:
		advice = javaFixtureLogAdvice
	}
	c.record(method.cause("fixture-marker", marker.anchor), advice, 16, anchors, append(related, anchors...))
}

func (c *javaScenarioClass) fixtureAlreadyCovered(anchor transit.Node) bool {
	for _, proof := range c.proofs[c.span(anchor).start] {
		if strings.HasPrefix(proof.cause, "fixture-") {
			return true
		}
	}
	return false
}

func javaFixtureSourcesOverlap(left, right []transit.Node) bool {
	for _, node := range left {
		if slices.ContainsFunc(right, func(other transit.Node) bool { return node.Equal(other) }) {
			return true
		}
	}
	return false
}
