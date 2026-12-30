package staticanalysis

import (
	"slices"
	"strings"
	"testing"
)

const (
	goEvidencePath    = "sample.go"
	evidencePackage   = "package fixture\n"
	externalFixture   = evidencePackage + "import outside \"example.invalid/provider\"\n"
	relativeFixture   = evidencePackage + "import outside \"./provider\"\n"
	ambiguousFixture  = externalFixture + "import outside \"example.invalid/second\"\n"
	moduleFixture     = evidencePackage + "import outside \"example.invalid/review/provider\"\n"
	moduleDeclaration = "module example.invalid/review\n"
	booleanUnverified = "boolean_parameter_type_unproven"
)

type goEvidenceCase struct {
	name, source, module, sibling string
	findings                      int
}

func TestStaticGoExternalDiscardEvidence(t *testing.T) {
	const callChain = "func f() { outside.New().Close() }\n"
	runStaticGoEvidenceCases(t, IgnoredError, externalGoErrorType, []goEvidenceCase{
		{name: "call chain", source: callChain},
		{name: "explicit receiver", source: "func f(value *outside.Worker) { value.Close() }"},
		{name: "inferred receiver", source: "func f() { value := outside.New(); value.Close() }"},
		{name: "generic call", source: "func f() { outside.Run[int]() }"},
		{name: "generic multi-argument call", source: "func f() { outside.Run[int, string]() }"},
		{name: "generic assignment", source: "func f() { _ = outside.Run[int]() }"},
		{name: "receiver alias", source: "type R = outside.Worker; func f(r R) { r.Close() }"},
		{name: "generic receiver", source: "func f(r outside.Worker[int]) { r.Close() }"},
		{name: "method expression", source: "func f(r *outside.Worker) { (*outside.Worker).Close(r) }"},
		{name: "composite literal", source: "func f() { outside.Worker{}.Close() }"},
		{name: "forward initializer", source: "var first = second; var second = outside.New(); func f() { first.Close() }"},
		{name: "opaque callback from a sibling field", source: evidencePackage + "func f(value Worker) { value.callback() }",
			sibling: "import outside \"example.invalid/provider\"; type Worker struct { callback outside.Callback }"},
		{name: "proven discard", source: callChain + "func g() { local() }; func local() error { return nil }", findings: 1},
	})
}

func TestStaticGoExternalValueProvenance(t *testing.T) {
	runStaticGoEvidenceCases(t, IgnoredError, externalGoErrorType, []goEvidenceCase{
		{name: "opaque aliased error result", source: "type Err = outside.Err; func g() Err { panic(1) }; func f() { g() }"},
		{name: "discarded imported slot", source: "func read() (outside.Value, error) { panic(1) }; " +
			"func f() { _, err := read(); _ = err }"},
		{name: "method on a result from a sibling",
			source:  evidencePackage + "func f() { _, value := open(); value.Close() }",
			sibling: "import outside \"example.invalid/provider\"; func open() (int, outside.Worker) { panic(1) }"},
		{name: "opaque range result", source: "func f() { for value := range outside.Rows() { value.Close() } }"},
		{name: "range from an opaque generic return", source: externalFixture + "import \"iter\"\n" +
			"func rows() iter.Seq2[outside.Worker, bool] { panic(1) }; " +
			"func f() { for value := range rows() { value.Close() } }"},
	})
	runStaticGoEvidenceCases(t, IgnoredError, discardUnverified, []goEvidenceCase{
		{name: "unresolved second slot", source: "func read() (outside.Value, Missing) { panic(1) }; " +
			"func f() { _, _ = read() }"},
		{name: "unresolved call type argument", source: "func open[T any]() outside.Worker { panic(1) }; " +
			"func f() { value := open[Missing](); value.Close() }"},
		{name: "unresolved type argument", source: externalFixture + "import \"iter\"\n" +
			"func rows() iter.Seq2[Missing, bool] { panic(1) }; " +
			"func f() { for value := range rows() { value.Close() } }"},
	})
}

func TestStaticGoTechnicalDiscardEvidence(t *testing.T) {
	const callChain = "func f() { outside.New().Close() }"
	runStaticGoEvidenceCases(t, IgnoredError, discardUnverified, []goEvidenceCase{
		{name: "mixed", source: "func f() { outside.New().Close(); missing.Close() }"},
		{name: "relative", source: relativeFixture + callChain},
		{name: "ambiguous", source: ambiguousFixture + callChain},
		{name: "shadowed", source: "func f(outside Missing) { outside.New().Close() }"},
		{name: "local module", source: moduleFixture + callChain, module: moduleDeclaration},
		{name: "conflict", source: "var outside Missing\n" + callChain},
		{name: "unresolved generic argument", source: "func f() { outside.Run[Missing]() }"},
		{name: "unresolved generic receiver", source: "func f(r outside.Worker[Missing]) { r.Close() }"},
		{name: "shadowed receiver type", source: `type R = outside.Worker
func f() {
	type R = Missing
	func(r R) { r.Close() }(nil)
}`},
		{name: "cyclic initializer", source: "var first = second; var second = first; func f() { first.Close() }"},
	})
}

func TestStaticGoExternalBooleanEvidence(t *testing.T) {
	runStaticGoEvidenceCases(t, MaxBooleanParameters, externalGoBooleanType, []goEvidenceCase{
		{name: "imported", source: "func f(a, b outside.Flag) {}"},
		{name: "aliased boolean parameter", source: "type Flag = outside.Flag; func f(a, b Flag) {}"},
		{name: "generic import", source: "func f(a, b outside.Flag[int]) {}"},
		{name: "confirmed parameters", source: "func f(a, b bool, c outside.Flag) {}", findings: 1},
	})
}

func TestStaticGoTechnicalBooleanEvidence(t *testing.T) {
	const parameters = "func f(a, b outside.Flag) {}"
	runStaticGoEvidenceCases(t, MaxBooleanParameters, booleanUnverified, []goEvidenceCase{
		{name: "mixed parameter types", source: "func f(a outside.Flag, b Missing) {}"},
		{name: "generic", source: "func f[T any](a outside.Flag, b T) {}"},
		{name: "unresolved parameter type argument", source: "func f(a, b outside.Flag[Missing]) {}"},
		{name: "invalid generic alias", source: evidencePackage + "type Flag[T any] = T; func f(a, b Flag[bool]) {}"},
		{name: "shadowed type argument", source: "func f() { int := 0; _ = func(a, b outside.Flag[int]) {}; _ = int }"},
		{name: "relative parameter type", source: relativeFixture + parameters},
		{name: "ambiguous parameter type", source: ambiguousFixture + parameters},
		{name: "local alias has no binding", source: `type Flag = bool
func outer() {
	type Flag = Missing
	_ = func(a, b Flag) {}
}`},
	})
}

func TestStaticGoLexicalBooleanEvidence(t *testing.T) {
	runStaticGoEvidenceCases(t, MaxBooleanParameters, "", []goEvidenceCase{
		{name: "integer shadows package boolean", source: `package fixture
type Flag = bool
func outer() {
	type Flag int
	_ = func(a, b Flag) {}
}`},
		{name: "boolean shadows package integer", source: `package fixture
type Flag int
func outer() {
	type Flag = bool
	_ = func(a, b Flag) {}
}`, findings: 1},
		{name: "instantiated boolean alias", source: evidencePackage +
			"type Flag[T any] = bool; func f(a, b Flag[int]) {}", findings: 1},
	})
}

func TestStaticGoPackageBooleanEvidence(t *testing.T) {
	const parameters = "func f(a, b Flag) {}"
	runStaticGoEvidenceCases(t, MaxBooleanParameters, "", []goEvidenceCase{
		{name: "sibling alias", source: evidencePackage + parameters, sibling: "type Flag = bool", findings: 1},
		{name: "sibling shadows builtin", source: evidencePackage + "type Flag = bool; " + parameters,
			sibling: "type bool int"},
	})
}

func TestStaticGoExternalReferenceEvidence(t *testing.T) {
	const holder = "type Holder struct { value outside.Value }"
	const generic = "type Holder struct { value outside.Value[int] }"
	runStaticGoEvidenceCases(t, MaxReferencedTypes, externalGoReference, []goEvidenceCase{
		{name: "field", source: holder},
		{name: "generic field", source: generic},
		{name: "generic receiver", source: "type Container[T any] struct{}; func (Container[T]) f(v T, w outside.Worker) {}"},
		{name: "opaque type argument", source: "type Container[T any] struct{}; " +
			"func (Container[T]) f(w outside.Worker[T]) {}"},
	})
	runStaticGoEvidenceCases(t, MaxDependenciesPerType, externalGoReference, []goEvidenceCase{
		{name: "field", source: holder},
		{name: "generic field", source: generic},
	})
}

func TestStaticGoTechnicalReferenceEvidence(t *testing.T) {
	const holder = "type Holder struct { value outside.Value }"
	const missing = "type Holder struct { value outside.Value[Missing] }"
	runStaticGoEvidenceCases(t, MaxReferencedTypes, unresolvedReference, []goEvidenceCase{
		{name: "mixed field types", source: "type Holder struct { value outside.Value; missing Missing }"},
		{name: "unresolved field type argument", source: missing},
		{name: "relative field type", source: relativeFixture + holder},
		{name: "ambiguous field type", source: ambiguousFixture + holder},
		{name: "local module", source: moduleFixture + holder, module: moduleDeclaration},
	})
	runStaticGoEvidenceCases(t, MaxDependenciesPerType, unresolvedReference, []goEvidenceCase{
		{name: "unresolved dependency type argument", source: missing},
	})
}

func runStaticGoEvidenceCases(t *testing.T, id RuleID, reason string, cases []goEvidenceCase) {
	t.Helper()
	policy := DefaultPolicy()
	for _, rule := range RuleIDs() {
		setting := policy.Rule(Go, rule)
		setting.Enabled = rule == id
		policy.Rules[Go][rule] = setting
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			result := pinnedStructuralResult(t, nil, tc.files(), policy)
			assertStaticGoEvidence(t, result, id, reason, tc.findings)
		})
	}
}

func (tc goEvidenceCase) files() map[string]string {
	source := tc.source
	if !strings.HasPrefix(source, evidencePackage) {
		source = externalFixture + source
	}
	files := map[string]string{goEvidencePath: source + "\n"}
	if tc.module != "" {
		files["go.mod"] = tc.module
	}
	if tc.sibling != "" {
		files["other.go"] = evidencePackage + tc.sibling + "\n"
	}
	return files
}

func assertStaticGoEvidence(t *testing.T, result Result, id RuleID, reason string, findings int) {
	t.Helper()
	evidenceOnly := slices.Contains([]string{externalGoErrorType, externalGoBooleanType, externalGoReference}, reason)
	status := Complete
	if reason != "" && !evidenceOnly {
		status = Partial
	}
	if result.Status != status || len(result.Findings) != findings {
		t.Errorf("status=%s, want %s, findings=%+v, want %d", result.Status, status, result.Findings, findings)
	}
	file := slices.IndexFunc(result.Coverage, func(file FileCoverage) bool { return file.Path == goEvidencePath })
	if file < 0 {
		t.Fatal("missing Go file coverage")
	}
	rules := result.Coverage[file].Rules
	rule := slices.IndexFunc(rules, func(rule RuleCoverage) bool { return rule.RuleID == id })
	if rule < 0 {
		t.Fatalf("missing coverage for %s", id)
	}
	got := rules[rule]
	if got.Reason != reason || got.EvidenceLimited != evidenceOnly {
		t.Errorf("coverage=%+v, want reason=%q and evidenceLimited=%t", got, reason, evidenceOnly)
	}
	if (got.Status == "violation") != (findings > 0) || (got.Status == "passed") != (findings == 0 && reason == "") {
		t.Errorf("unexpected rule status in %+v", got)
	}
}

func TestStaticGoCompoundBooleanAliases(t *testing.T) {
	const parameters = "func compound(a, b Flag) {}"
	runStaticGoEvidenceCases(t, MaxBooleanParameters, "", []goEvidenceCase{
		{name: "pointer", source: evidencePackage + "type Flag = *bool; " + parameters},
		{name: "pointer in sibling file", source: evidencePackage + parameters, sibling: "type Flag = *bool"},
		{name: "qualified pointer", source: "type Flag = *outside.Flag; " + parameters},
		{name: "map", source: evidencePackage + "type Flag = map[string]bool; " + parameters},
		{name: "slice", source: evidencePackage + "type Flag = []bool; " + parameters},
		{name: "function", source: evidencePackage + "type Flag = func() bool; " + parameters},
		{name: "channel", source: evidencePackage + "type Flag = chan bool; " + parameters},
		{name: "struct", source: evidencePackage + "type Flag = struct { v bool }; " + parameters},
		{name: "interface", source: evidencePackage + "type Flag = interface { Value() bool }; " + parameters},
		{name: "array", source: evidencePackage + "type Flag = [2]bool; " + parameters},
		{name: "through alias in sibling file", source: evidencePackage + parameters,
			sibling: "type Flag = Switches; type Switches = []bool"},
	})
}

func TestStaticGoGenericDependencies(t *testing.T) {
	const genericField = "type C[T any] struct { value T }"
	const genericConstructor = "type C[T any] struct{}; func NewC[T any](value *T) *C[T] { return nil }"
	const packageType = "type T struct{}; "
	for _, tc := range []goEvidenceCase{
		{name: "field parameter", source: evidencePackage + genericField},
		{name: "shadowed field parameter", source: evidencePackage + packageType + genericField},
		{name: "shadowed constructor parameter", source: evidencePackage + packageType + genericConstructor},
		{name: "named package dependency", source: evidencePackage + packageType + "type C struct { value T }", findings: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := DefaultPolicy()
			for _, id := range RuleIDs() {
				setting := policy.Rule(Go, id)
				setting.Enabled = id == MaxDependenciesPerType
				if setting.Enabled {
					setting.Threshold = 0
				}
				policy.Rules[Go][id] = setting
			}
			result := pinnedStructuralResult(t, nil, tc.files(), policy)
			assertStaticGoEvidence(t, result, MaxDependenciesPerType, "", tc.findings)
		})
	}
}

func TestStaticGoDiscardKnownNonError(t *testing.T) {
	runStaticGoEvidenceCases(t, IgnoredError, "", []goEvidenceCase{
		{name: "nonerror with opaque argument", source: "func f() { use(outside.Next().Name) }",
			sibling: "func use(input int) string { return \"\" }"},
		{name: "nonerror with invalid argument", source: "func f() { use(\"bad\") }",
			sibling: "func use(input int) string { return \"\" }"},
	})
}

func TestStaticGoPackageGenericDiscard(t *testing.T) {
	const explicitCall = "func f() { discard[int]() }"
	const errorResult = "func discard[T any]() error { return nil }"
	runStaticGoEvidenceCases(t, IgnoredError, "", []goEvidenceCase{
		{name: "explicit package instantiation", source: evidencePackage + explicitCall, sibling: errorResult, findings: 1},
		{name: "known error alias", source: evidencePackage +
			"type Err = error; func g() Err { return nil }; func f() { g() }", findings: 1},
		{name: "instantiated nonerror result", source: evidencePackage + explicitCall,
			sibling: "func discard[T any]() T { panic(1) }"},
		{name: "fixed error alongside a type parameter", source: evidencePackage + "func f() { _, _ = discard[int]() }",
			sibling: "func discard[T any]() (T, error) { panic(1) }", findings: 1},
	})
	runStaticGoEvidenceCases(t, IgnoredError, discardUnverified, []goEvidenceCase{
		{name: "opaque function constraints", source: evidencePackage + explicitCall,
			sibling: "func discard[T ~string]() error { return nil }"},
		{name: "invalid type argument count", source: evidencePackage + "func f() { discard[int, string]() }",
			sibling: errorResult},
		{name: "invalid value argument count", source: evidencePackage + "func f() { discard[int](1) }",
			sibling: errorResult},
	})
}
