package staticanalysis

import (
	"go/token"
	"go/types"
	"testing"
)

func TestGoDiscardExternalOperandProvenance(t *testing.T) {
	runStaticGoEvidenceCases(t, IgnoredError, externalGoErrorType, []goEvidenceCase{
		{name: "callback body", source: "func run() { outside.Run(func() { n := missing(); _ = n }) }"},
		{name: "conversion", source: "func run() { n := int(outside.Size()); outside.Run(n) }"},
		{name: "index", source: "func run() { n := outside.Text()[0]; outside.Run(n) }"},
		{name: "arithmetic", source: "func run() { n := outside.Size() + 1; outside.Run(n) }"},
		{name: "assertion", source: "func run(input outside.Value) { n := input.(int); outside.Run(n) }"},
		{name: "field", source: "type local struct{ val outside.Value }; " +
			"func run(w local) { n := w.val; outside.Run(n) }"},
		{name: "promoted method", source: "type local struct { outside.Buffer }; " +
			"func run(w local) { n := w.Bytes(); outside.Run(n) }"},
		{name: "range binding", source: "func run(values []outside.Value) { " +
			"for _, n := range values { outside.Run(n) } }"},
		{name: "type switch binding", source: "func run(v any) { " +
			"switch n := v.(type) { case outside.Value: outside.Run(n) } }"},
	})
}

func TestGoDiscardPreservesUnknownOperandProvenance(t *testing.T) {
	runStaticGoEvidenceCases(t, IgnoredError, discardUnverified, []goEvidenceCase{
		{name: "callback signature", source: "func run() { outside.Run(func(n Missing) {}) }"},
		{name: "referenced callback signature", source: "func callback(n Missing) {}; " +
			"func run() { outside.Run(callback) }"},
		{name: "immediately invoked function", source: "func run() { outside.Run(func() any { return missing }()) }"},
		{name: "argument initializer", source: "func run(n Missing) { m := outside.Size(n); outside.Run(m) }"},
		{name: "mixed initializer", source: "func run(n Missing) { m := outside.Size() + n; outside.Run(m) }"},
		{name: "invalid initializer", source: "func run() { m := 1 + true; outside.Run(m) }"},
		{name: "invalid direct expression", source: "func run() { outside.Run(1 + true) }"},
		{name: "invalid mixed expression", source: "func run() { n := outside.Size() + (1 + true); outside.Run(n) }"},
		{name: "invalid mixed conversion", source: "func run() { n := outside.Size() + int(\"bad\"); outside.Run(n) }"},
		{name: "type switch guard", source: "func run(v Missing) { " +
			"switch n := v.(type) { case outside.Value: outside.Run(n) } }"},
		{name: "missing local embedding", source: "type local struct { outside.Buffer; Missing }; " +
			"func run(w local) { n := w.Bytes(); outside.Run(n) }"},
		{name: "missing field in mixed initializer", source: "func run(w struct{}) { " +
			"n := w.missing + outside.Size(); outside.Run(n) }"},
		{name: "missing local return type", source: "func value() Missing { panic(0) }; " +
			"func run() { n := value(); outside.Run(n) }"},
		{name: "missing type argument", source: "func run() { n := outside.Size[Missing](); outside.Run(n) }"},
		{name: "local import operand", source: moduleFixture + "import remote \"example.invalid/other\"\n" +
			"func run(n outside.Value) { remote.Run(n) }", module: moduleDeclaration},
	})
}

func TestGoDiscardUsesPinnedMethodResultProvenance(t *testing.T) {
	before := map[string]string{
		goModuleFile: moduleDeclaration,
		"worker/value.go": "package worker\nimport \"example.invalid/external\"\n" +
			"type Worker struct {}\nfunc (Worker) Read() external.Value { panic(0) }\n",
	}
	source := externalFixture + "import \"example.invalid/review/worker\"\n" +
		"func run(w worker.Worker) { n := w.Read(); outside.Run(n) }"
	report := pinnedGoTypeResult(t, before, source, goEvidencePolicy(IgnoredError))
	assertStaticGoEvidence(t, report, IgnoredError, externalGoErrorType, 0)
}

func TestGoDiscardAcceptsPinnedLocalOperand(t *testing.T) {
	before := map[string]string{
		goModuleFile:      moduleDeclaration,
		"worker/value.go": "package worker\ntype Value struct{}\n",
	}
	source := externalFixture + "import \"example.invalid/review/worker\"\n" +
		"func run(n *worker.Value) { outside.Run(n) }"
	report := pinnedGoTypeResult(t, before, source, goEvidencePolicy(IgnoredError))
	assertStaticGoEvidence(t, report, IgnoredError, externalGoErrorType, 0)
}

func TestGoDiscardBoundsSharedSignatureInspection(t *testing.T) {
	var actual types.Type = types.Typ[types.Int]
	for range 8 {
		params := types.NewTuple(
			types.NewParam(token.NoPos, nil, "first", actual),
			types.NewParam(token.NoPos, nil, "second", actual),
		)
		actual = types.NewSignatureType(nil, nil, nil, params, nil, false)
	}
	proof := goOperandFacts{remaining: 20}
	if !proof.typeInvalid(actual) || proof.remaining != 0 {
		t.Fatalf("expected unverified type at the operand budget limit, remaining %d", proof.remaining)
	}
}
