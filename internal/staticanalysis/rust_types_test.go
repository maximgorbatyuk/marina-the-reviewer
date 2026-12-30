package staticanalysis

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestStaticRustTypeScope(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	write := func(name, contents string) {
		writeFixtureSource(t, filepath.Join(repo, name), contents)
	}
	write("models.rs", `mod inner {
    struct Service;
    struct Logger;
    type Flag = bool;
    struct Widget { service: Service }
    impl Widget {
        fn new(service: Service) -> Self { Self { service } }
        fn start(&self, flag: Flag) {}
    }
    impl Widget { fn stop(&self) {} }
}
mod other {
    struct Widget;
    impl Widget { fn stop(&self) {} }
}
`)
	base := commitFixture(t, repo, "base")
	write("models.rs", `mod inner {
    struct Service;
    struct Logger;
    type Flag = bool;
    struct Widget { service: Service, logger: Logger }
    impl Widget {
        fn new(service: Service, logger: Logger) -> Self { Self { service, logger } }
        fn start(&self, flag: Flag, enabled: bool) {}
        fn stop(&self) {}
    }
    impl Widget {
        fn resume(&self) {}
    }
}
mod other {
    struct Widget;
    impl Widget { fn stop(&self) {} }
}
`)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	want := map[RuleID][2]int{
		"MAX_METHODS_PER_TYPE": {2, 3}, "MAX_FIELDS_PER_TYPE": {1, 2}, "MAX_DEPENDENCIES_PER_TYPE": {1, 2},
		"MAX_REFERENCED_TYPES": {1, 2}, "MAX_BOOLEAN_PARAMETERS": {1, 2},
	}
	policy := DefaultPolicy()
	for id, values := range want {
		if setting, enabled := policy.Rules[Rust][id]; enabled {
			setting.Threshold = values[0]
			policy.Rules[Rust][id] = setting
		}
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || len(result.Findings) != len(want) {
		t.Fatalf("unexpected Rust type report %s with findings %+v and coverage %+v: %v", result.Status, result.Findings, result.Coverage, err)
	}
	for _, finding := range result.Findings {
		values, exists := want[finding.RuleID]
		if !exists || finding.Base == nil || finding.Head == nil || *finding.Base != values[0] || *finding.Head != values[1] ||
			finding.Path != "models.rs" || finding.DeclaringType != "inner::Widget" {
			t.Errorf("unexpected Rust metric: %+v", finding)
		}
		delete(want, finding.RuleID)
	}
}

func TestStaticRustCrossFileTypeScope(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	writeFixtureSource(t, filepath.Join(repo, "parts.rs"), `pub struct Widget;
impl Widget { pub fn existing(&self) {} }
`)
	root := filepath.Join(repo, "lib.rs")
	writeFixtureSource(t, root, `mod parts;
mod unrelated { pub struct Widget; }
impl crate::parts::Widget { pub fn start(&self) {} }
`)
	base := commitFixture(t, repo, "base")
	writeFixtureSource(t, root, `mod parts;
mod unrelated { pub struct Widget; }
impl crate::parts::Widget {
    pub fn start(&self) {}
    pub fn resume(&self) {}
}
`)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	const methods RuleID = "MAX_METHODS_PER_TYPE"
	if setting, enabled := policy.Rules[Rust][methods]; enabled {
		setting.Threshold = 2
		policy.Rules[Rust][methods] = setting
	}
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || len(result.Findings) != 1 {
		t.Fatalf("unexpected cross-file Rust report %s with findings %+v: %v", result.Status, result.Findings, err)
	}
	finding := result.Findings[0]
	if finding.RuleID != methods || finding.Path != "lib.rs" || finding.Base == nil || *finding.Base != 2 || finding.Head == nil || *finding.Head != 3 ||
		len(finding.Related) != 2 || finding.Related[0].Path != "parts.rs" || finding.Related[1].Path != "parts.rs" {
		t.Errorf("unexpected cross-file Rust metric: %+v", finding)
	}
}

func TestStaticRustTypeEvidence(t *testing.T) {
	const source = `struct Service;
struct Logger;
struct Tuple(Service, pub Logger, bool);
trait Runner {
    fn declared(&self, service: Service);
    fn provided(&self) {}
}
impl Runner for Tuple {
    fn declared(&self, service: Service) {}
}
impl Tuple {
    fn start(&self) { let explicit: Logger; }
}
mod primitive {
    type Flag = bool;
    fn proven(first: Flag, second: bool, borrow: &bool, tuple: (bool, bool)) {}
}
mod shadowed {
    struct bool;
    fn shadowed(first: bool, second: bool) {}
}
mod external {
    use vendor::Flag;
    fn opaque(first: Flag, second: Flag) {}
}
mod gated {
    struct Packet(#[cfg(feature="extra")] pub crate::Service, bool);
}
`
	metrics, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "proof.rs", Content: source}, ".rs")
	if err != nil || !metrics.complete {
		t.Fatalf("Rust evidence unavailable: %+v, %v", metrics, err)
	}
	want := map[string][2]int{"proven": {2, 0}, "shadowed": {0, 0}, "opaque": {0, 2}}
	for _, function := range metrics.functions {
		if expected, ok := want[function.name]; ok {
			actual := [2]int{function.values[MaxBooleanParameters], function.booleanUnknown}
			if actual != expected {
				t.Errorf("boolean proof for %s = %v, want %v", function.name, actual, expected)
			}
			delete(want, function.name)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing functions: %+v", want)
	}
	var tuple, runner, packet *typePart
	for i := range metrics.types {
		part := &metrics.types[i]
		switch part.name {
		case "Tuple":
			if !part.extension {
				tuple = part
			}
		case "Runner":
			runner = part
		case "gated::Packet":
			packet = part
		}
	}
	if tuple == nil || tuple.fields != 3 || len(tuple.dependencies) != 2 || runner == nil || len(runner.methods) != 2 || packet == nil || packet.reasons[MaxFieldsPerType] != rustConditionalCompilation {
		t.Fatalf("unexpected Rust type evidence: %+v", metrics.types)
	}
}

func TestStaticRustPinnedScopedTypeReferences(t *testing.T) {
	repo := t.TempDir()
	fixtureGit(t, repo, "init", "-q")
	write := func(name, source string) {
		full := filepath.Join(repo, name)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		writeFixtureSource(t, full, source)
	}
	write("scopes/lib.rs", `pub mod nested {
    pub mod storage { pub struct Record; impl Record { pub fn lookup(&self) {} } }
    pub mod augment {}
}
pub mod storage { pub struct Record; impl Record { pub fn lookup(&self) {} } }
`)
	write("redirect/lib.rs", `#[path = "parts/reader.rs"]
mod addon;
pub struct Reader;
impl Reader { pub fn status(&self) {} }
`)
	write("redirect/parts/reader.rs", `impl crate::Reader { pub fn open(&self) {} }
`)
	write("aliases/lib.rs", `pub struct bool;
pub mod options { pub type Setting = bool; }
use crate::options::Setting as Chosen;
pub fn use_setting(a: Chosen) -> Chosen { a }
`)
	base := commitFixture(t, repo, "base")
	write("scopes/lib.rs", `pub mod nested {
    pub mod storage { pub struct Record; impl Record { pub fn lookup(&self) {} } }
    pub mod augment {
        use super::storage::Record as Target;
        impl Target { pub fn refresh(&self) {} }
    }
    impl self::storage::Record { pub fn save(&self) {} }
}
pub mod storage { pub struct Record; impl Record { pub fn lookup(&self) {} } }
`)
	write("redirect/lib.rs", `pub struct Reader;
impl Reader {
    pub fn status(&self) {}
    pub fn open(&self) {}
}
`)
	write("aliases/lib.rs", `pub struct bool;
pub mod options { pub type Setting = bool; }
use crate::options::Setting as Chosen;
pub fn use_setting(a: Chosen, b: Chosen) -> Chosen { a && b }
`)
	head := commitFixture(t, repo, "head")
	snapshot, err := review.Prepare(t.Context(), review.PrepareOptions{Repository: repo, Base: base, Head: head})
	if err != nil {
		t.Fatal(err)
	}
	selection, err := Select(t.Context(), snapshot)
	if err != nil {
		t.Fatal(err)
	}
	policy := DefaultPolicy()
	methods := policy.Rule(Rust, MaxMethodsPerType)
	methods.Threshold = 1
	policy.Rules[Rust][MaxMethodsPerType] = methods
	result, err := selection.Analyze(t.Context(), policy)
	if err != nil || result.Status != Complete || len(result.Findings) != 2 {
		t.Fatalf("Rust scoped type report %s with findings %+v and coverage %+v: %v", result.Status, result.Findings, result.Coverage, err)
	}
	boolean, methodsFinding := result.Findings[0], result.Findings[1]
	if boolean.Path != "aliases/lib.rs" || boolean.RuleID != MaxBooleanParameters || boolean.Symbol != "use_setting" ||
		boolean.Base == nil || *boolean.Base != 1 || boolean.Head == nil || *boolean.Head != 2 {
		t.Errorf("unexpected alias metric: %+v", boolean)
	}
	if methodsFinding.Path != "scopes/lib.rs" || methodsFinding.RuleID != MaxMethodsPerType || methodsFinding.DeclaringType != "nested::storage::Record" ||
		methodsFinding.Base == nil || *methodsFinding.Base != 1 || methodsFinding.Head == nil || *methodsFinding.Head != 3 {
		t.Errorf("unexpected scoped method metric: %+v", methodsFinding)
	}
}

func TestStaticRustInlineModuleMetadata(t *testing.T) {
	const source = `#[path = "parts/reader.rs"]
mod selected;
#[cfg(feature = "alt")]
#[path = "parts/reader.rs"]
mod conditional;
#[path = "../neighbor.rs"]
mod traversal;
mod outer {
    type Name = u8;
    mod nested {
        use super::super::Name as FileName;
        use super::super::super::Model as Previous;
        fn read(first: FileName, second: Previous) {}
    }
}
`
	metrics, err := parseRustMetrics(t.Context(), &review.SourceSnapshot{Path: "physical.rs", Content: source}, ".rs")
	if err != nil || !metrics.complete || len(metrics.functions) != 1 {
		t.Fatalf("missing Rust module evidence: %+v, %v", metrics, err)
	}
	for key, want := range map[string]string{"module:selected": "path:parts/reader.rs", "module:conditional": "conditional", "module:traversal": "conditional"} {
		if got := metrics.typeAliases[key]; got != want {
			t.Errorf("module marker %q = %q, want %q", key, got, want)
		}
	}
	references := metrics.functions[0].booleanReferences
	if len(references) != 2 || references[0].name != "self::Name" || references[1].name != "super::Model" {
		t.Errorf("unexpected references at physical module boundary: %+v", references)
	}
}
