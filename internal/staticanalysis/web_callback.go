package staticanalysis

import (
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/xo/transit"
)

func (m *webSemanticCollector) recordTestCallback(call transit.Node, scope *webValueScope) {
	target, _ := call.ChildByFieldName("function")
	name := m.identifier(target)
	role := name
	if webJestMockCall(call, m.source) {
		name, role = "jest", "jest.mock"
	}
	switch role {
	case "jest.mock", "test", "it", "describe", "beforeAll", "beforeEach", "afterAll", "afterEach":
	default:
		return
	}
	for frame := scope; frame != nil; frame = frame.parent {
		if frame.dynamic || frame.resolve(name, false) != nil {
			return
		}
	}
	arguments, _ := call.ChildByFieldName("arguments")
	values := webExpressionChildren(arguments)
	callbackArg, label := 0, ""
	switch role {
	case "jest.mock", "test", "it", "describe":
		callbackArg = 1
		if len(values) <= callbackArg || values[0].Kind() != "string" {
			return
		}
		raw := values[0].Text(m.source)
		var ok bool
		label, ok = webDuplicateStringValue(raw[1:len(raw)-1], false, false)
		if !ok {
			return
		}
	}
	if len(values) > callbackArg && webFunction(values[callbackArg].Kind()) {
		m.callbacks[values[callbackArg].StartByte()] = review.Hash(role + "\x00" + label)
	}
}
