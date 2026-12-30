package staticanalysis

import "testing"

func TestStaticGoConditionalErrorShadow(t *testing.T) {
	before := map[string]string{
		"shadow.go": "//go:build custom\n\n" + evidencePackage + "type error int\n",
	}
	source := evidencePackage + "func check() error { panic(0) }; func run() { check() }\n"
	report := pinnedGoTypeResult(t, before, source, goEvidencePolicy(IgnoredError))
	assertStaticGoEvidence(t, report, IgnoredError, "go_package_error_binding_shadowed", 0)
}

func TestStaticGoConditionalBooleanShadow(t *testing.T) {
	before := map[string]string{
		"shadow.go": "//go:build custom\n\n" + evidencePackage + "type bool int\n",
	}
	source := evidencePackage + "func run(a, b bool) {}\n"
	report := pinnedGoTypeResult(t, before, source, goEvidencePolicy(MaxBooleanParameters))
	assertStaticGoEvidence(t, report, MaxBooleanParameters, booleanUnverified, 0)
}

func TestStaticGoFallbackCannotUseTestOnlyFunction(t *testing.T) {
	report := pinnedStructuralResult(t, nil, map[string]string{
		"sample.go":      evidencePackage + "func run() { _ = check() }\n",
		"worker_test.go": evidencePackage + "func check() error { return nil }\n",
		"broken.go":      evidencePackage + "func\n",
	}, goEvidencePolicy(IgnoredError))
	assertStaticGoEvidence(t, report, IgnoredError, discardUnverified, 0)
}

func TestStaticGoDuplicateLocalCallee(t *testing.T) {
	before := map[string]string{
		"a.go": evidencePackage + "func check() error { return nil }\n",
		"b.go": evidencePackage + "func check() int { return 0 }\n",
	}
	report := pinnedGoTypeResult(t, before, evidencePackage+"func run() { _ = check() }\n", goEvidencePolicy(IgnoredError))
	assertStaticGoEvidence(t, report, IgnoredError, discardUnverified, 0)
}

func TestStaticGoDuplicateImportedCallee(t *testing.T) {
	before := map[string]string{
		"go.mod":      moduleDeclaration,
		"worker/a.go": "package worker\nfunc Check() error { return nil }\n",
		"worker/b.go": "package worker\nfunc Check() int { return 0 }\n",
	}
	source := evidencePackage + "import \"example.invalid/review/worker\"\nfunc run() { worker.Check() }\n"
	report := pinnedGoTypeResult(t, before, source, goEvidencePolicy(IgnoredError))
	assertStaticGoEvidence(t, report, IgnoredError, discardUnverified, 0)
}
