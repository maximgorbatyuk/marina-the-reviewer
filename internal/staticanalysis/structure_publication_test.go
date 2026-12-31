package staticanalysis

import (
	"fmt"
	"strings"
	"testing"
)

func structurePublicationPolicy(language Language, active RuleID) Policy {
	policy := DefaultPolicy()
	for id, settings := range policy.Rules[language] {
		settings.Enabled = id == active
		policy.Rules[language][id] = settings
	}
	return policy
}

func TestStructurePublicationIgnoresImportsAndKeepsExecutableBlocks(t *testing.T) {
	var imports, executable strings.Builder
	for i := range defaultDuplicateCodeBlockLines {
		fmt.Fprintf(&imports, "import shared.adapters.Adapter%d;\n", i)
		fmt.Fprintf(&executable, "    apply(operations[%d]);\n", i)
	}
	for name, test := range map[string]struct {
		header, statements string
		findings           int
	}{
		"imports":    {header: imports.String()},
		"statements": {statements: executable.String(), findings: 1},
	} {
		t.Run(name, func(t *testing.T) {
			source := func(owner string) string {
				return "package example;\n" + test.header + "class " + owner + " {\n  void update(int[] operations) {\n" + test.statements + "    finish" + owner + "();\n  }\n}\n"
			}
			report := pinnedStructuralResult(t, map[string]string{"First.java": source("First")},
				map[string]string{"First.java": source("First"), "Second.java": source("Second")}, structurePublicationPolicy(Java, DuplicateCodeBlocks))
			if len(report.Findings) != test.findings {
				t.Fatalf("wanted %d repeated executable blocks, got %+v", test.findings, report.Findings)
			}
			if test.findings != 0 {
				finding := report.Findings[0]
				want := Range{StartLine: 4, StartColumn: 5, EndLine: 3 + defaultDuplicateCodeBlockLines, EndColumn: 26}
				if finding.Head == nil || *finding.Head != defaultDuplicateCodeBlockLines || finding.Range != want ||
					len(finding.Related) != 1 || finding.Related[0] != (RelatedLocation{"First.java", want}) {
					t.Fatalf("both block locations must cover the executable statements: %+v", finding)
				}
			}
		})
	}
}

func TestStructurePublicationClassifiesJestDuplicateMethods(t *testing.T) {
	policy := structurePublicationPolicy(JavaScript, DuplicateMethods)
	for name, test := range map[string]struct {
		body     string
		eligible bool
	}{
		"fallback proxy": {body: "new Proxy({}, { get: (target, key) => target[key] ?? (() => null) })", eligible: true},
		"identity":       {body: "({ render: value => value })"},
		"forwarding":     {body: "({ run: (...args) => mockRun(...args) })"},
		"wrapper":        {body: "({ render: ({ children }) => <span>{children}</span> })"},
	} {
		t.Run(name, func(t *testing.T) {
			const path = "sample.test.jsx"
			first := "jest.mock('first-module', () => " + test.body + ");\n"
			second := "jest.mock('second-module', () => " + test.body + ");\n"
			report := pinnedStructuralResult(t, map[string]string{path: first}, map[string]string{path: first + second}, policy)
			var inline int
			for _, finding := range report.Findings {
				if finding.Publication != nil && finding.Publication.InlineEligible {
					inline++
					if !strings.Contains(finding.Message, "Jest") || !strings.Contains(finding.Message, "инициализац") ||
						finding.Range.StartLine != 2 || len(finding.Related) != 1 || finding.Related[0].Range.StartLine != 1 {
						t.Errorf("missing safe Jest remediation or verified locations: %+v", finding)
					}
				}
			}
			if len(report.Findings) == 0 || (inline == 1) != test.eligible || inline > 1 {
				t.Fatalf("expected a repeated body and eligible=%v, got %+v", test.eligible, report.Findings)
			}
		})
	}
}

func TestStructurePublicationAnchorsJavaCallChain(t *testing.T) {
	policy := structurePublicationPolicy(Java, MaxCallChainLength)
	const before = "import org.springframework.test.web.servlet.MockMvc;\n" +
		"import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.*;\n" +
		"import static org.hamcrest.Matchers.*;\n" +
		"import static org.mockito.Mockito.when;\n" +
		"class Example {\n  MockMvc client;\n  void check(Object request) throws Exception {\n  }\n}\n"
	for name, test := range map[string]struct {
		exclusions string
		fixture    string
		matcher    string
		eligible   bool
	}{
		"reuse fixture values":  {"first,second", "when(source.read()).thenReturn(response(first, second));", "not(containsString(%s))", true},
		"fixed expected values": {`"alpha","beta"`, "when(source.read()).thenReturn(response(first, second));", "not(containsString(%s))", false},
		"unrelated variables":   {"first,second", "log(first, second);", "not(containsString(%s))", false},
		"ordinary comparisons":  {"first,second", "when(source.read()).thenReturn(response(first, second));", "not(is(%s))", false},
	} {
		t.Run(name, func(t *testing.T) {
			const chainStart = "    client.perform(request)\n" +
				"      .andExpect(status().isOk())\n" +
				"      .andExpect(jsonPath(\"$.state\").value(\"ready\"))\n"
			values := strings.Split(test.exclusions, ",")
			chain := chainStart
			for _, value := range values {
				chain += "      .andExpect(content().string(" + fmt.Sprintf(test.matcher, value) + "))\n"
			}
			after := strings.Replace(before, "  }\n",
				"    String first = \"alpha\";\n    String second = \"beta\";\n"+
					"    "+test.fixture+"\n"+strings.TrimSuffix(chain, "\n")+";\n  }\n", 1)
			const path = "Example.java"
			report := pinnedStructuralResult(t, map[string]string{path: before}, map[string]string{path: after}, policy)
			if len(report.Findings) != 1 {
				t.Fatalf("expected a chain measurement: %+v", report.Findings)
			}
			finding := report.Findings[0]
			if finding.Publication == nil || finding.Publication.InlineEligible != test.eligible ||
				finding.Range.StartLine != 11 || finding.Range.StartColumn != 5 || finding.Range.EndLine != 15 ||
				finding.SymbolRange == nil || finding.SymbolRange.StartLine != 7 ||
				finding.Base == nil || *finding.Base != 0 || finding.Head == nil || *finding.Head != 5 {
				t.Fatalf("expected measurement and eligible=%v at the actual call: %+v", test.eligible, finding)
			}
			if test.eligible && !strings.Contains(finding.Message, "один запрос") {
				t.Errorf("remediation must preserve a single request: %s", finding.Message)
			}
		})
	}
}

func TestStructurePublicationChoosesActionsInNestedTernary(t *testing.T) {
	policy := structurePublicationPolicy(TypeScript, NestedTernaryOperator)
	for name, test := range map[string]struct {
		old, current string
		eligible     bool
	}{
		"new handlers": {
			`<button onClick={ready ? reopen : cancel}>Retry</button>`,
			`<button onClick={ready ? reopen : pending ? verify : cancel}>Retry</button>`, true,
		},
		"values": {`ready ? "yes" : "no"`, `ready ? "yes" : pending ? "later" : "no"`, false},
		"same action": {
			`ready ? reopen() : cancel()`, `ready ? reopen() : pending ? cancel() : cancel()`, false,
		},
	} {
		t.Run(name, func(t *testing.T) {
			const path = "screen.tsx"
			source := func(expression string) string {
				return "function controls(ready: boolean, pending: boolean, reopen: () => void, verify: () => void, cancel: () => void) {\n  return " + expression + ";\n}\n"
			}
			report := pinnedStructuralResult(t, map[string]string{path: source(test.old)}, map[string]string{path: source(test.current)}, policy)
			if len(report.Findings) != 1 {
				t.Fatalf("expected a single new ternary: %+v", report.Findings)
			}
			finding := report.Findings[0]
			if finding.Publication == nil || finding.Publication.InlineEligible != test.eligible || finding.Severity != Warning ||
				finding.Range.StartLine != 2 || len(finding.Related) != 1 || finding.Related[0].Range.StartLine != 2 {
				t.Fatalf("expected warning with verified ranges and eligible=%v: %+v", test.eligible, finding)
			}
		})
	}
}

func TestStructurePublicationPreservesNumericSettingsAndMeasurements(t *testing.T) {
	const path = "Example.java"
	const original = "class Example {\n  void work() {\n    int first = 1;\n  }\n}\n"
	const expanded = "class Example {\n  void work() {\n    int first = 1;\n    int second = 2;\n    consume(first, second);\n  }\n  void stop() {}\n}\n"
	for rule, test := range map[RuleID]struct {
		threshold, value, base int
	}{
		MaxLineLength:     {26, 27, -1},
		MaxFunctionLines:  {4, 5, 3},
		MaxLocalVariables: {1, 2, 1},
		MaxMethodsPerType: {1, 2, 1},
	} {
		t.Run(string(rule), func(t *testing.T) {
			policy := structurePublicationPolicy(Java, rule)
			previous := map[string]string{path: original}
			current := map[string]string{path: expanded}
			set := func(enabled bool, threshold int) {
				policy.Rules[Java][rule] = RuleSettings{Enabled: enabled, Severity: Error, Threshold: threshold}
			}
			set(true, test.threshold)
			report := pinnedStructuralResult(t, previous, current, policy)
			if len(report.Findings) != 1 {
				t.Fatalf("expected one diagnostic: %+v", report.Findings)
			}
			finding := report.Findings[0]
			if finding.RuleID != rule || finding.Severity != Error || finding.Head == nil || *finding.Head != test.value ||
				finding.Threshold == nil || finding.Threshold.Value != test.threshold ||
				finding.Publication == nil || finding.Publication.InlineEligible || finding.Publication.SuppressionReason != "low_actionability" {
				t.Fatalf("expected preserved measurement with no inline: %+v", finding)
			}
			if test.base < 0 && finding.Base != nil || test.base >= 0 && (finding.Base == nil || *finding.Base != test.base) {
				t.Errorf("unexpected baseline measurement: %+v", finding)
			}
			set(true, test.value)
			if equal := pinnedStructuralResult(t, previous, current, policy); len(equal.Findings) != 0 {
				t.Errorf("metric equal to configured maximum produced %+v", equal.Findings)
			}
			set(false, test.threshold)
			if disabled := pinnedStructuralResult(t, previous, current, policy); len(disabled.Findings) != 0 {
				t.Errorf("disabled metric produced %+v", disabled.Findings)
			}
			set(true, test.threshold)
			policy.ExcludePathPrefixes = []string{path}
			if excluded := pinnedStructuralResult(t, previous, current, policy); len(excluded.Findings) != 0 {
				t.Errorf("excluded source produced %+v", excluded.Findings)
			}
		})
	}
}

func TestStructurePublicationAnchorsCallChainsAcrossLanguages(t *testing.T) {
	for language, test := range map[Language]struct {
		path, prefix, chain, suffix string
		column                      int
	}{
		Go:         {"example.go", "package sample\nfunc build() {\n  ", "start().Configure().Finish()", "\n}\n", 3},
		Rust:       {"example.rs", "fn build() {\n\n  ", "start().configure().finish()", ";\n}\n", 3},
		JavaScript: {"example.js", "function build() {\n\n  ", "start().configure().finish()", ";\n}\n", 3},
		TypeScript: {"example.ts", "function build(): void {\n\n  ", "start().configure().finish()", ";\n}\n", 3},
		CSharp:     {"Example.cs", "class Example {\n  void Build() {\n    ", "Start().Configure().Finish()", ";\n  }\n}\n", 5},
	} {
		t.Run(string(language), func(t *testing.T) {
			policy := structurePublicationPolicy(language, MaxCallChainLength)
			policy.Rules[language][MaxCallChainLength] = RuleSettings{Enabled: true, Severity: Info, Threshold: 2}
			source := test.prefix + test.chain + test.suffix
			report := pinnedStructuralResult(t, nil, map[string]string{test.path: source}, policy)
			want := Range{3, test.column, 3, test.column + len(test.chain)}
			if len(report.Findings) != 1 {
				t.Fatalf("expected one diagnostic at %+v: %+v", want, report.Findings)
			}
			finding := report.Findings[0]
			if finding.Range != want || finding.SymbolRange == nil || finding.Head == nil || *finding.Head != 3 ||
				finding.Publication == nil || finding.Publication.InlineEligible {
				t.Fatalf("expected an exact range %+v and a diagnostic: %+v", want, finding)
			}
		})
	}
}

func TestStructurePublicationConfirmsRepeatedCallsInOneJavaClass(t *testing.T) {
	const path = "Example.java"
	for _, rule := range []RuleID{DuplicateMethods, DuplicateCodeBlocks} {
		t.Run(string(rule), func(t *testing.T) {
			policy := structurePublicationPolicy(Java, rule)
			settings := policy.Rule(Java, rule)
			if rule == DuplicateCodeBlocks {
				settings.Threshold = 2
				policy.Rules[Java][rule] = settings
			}
			method := func(name, end string) string {
				return "  void " + name + "(Input data) {\n    recorder.open(data);\n    recorder.record(data);\n" + end + "  }\n"
			}
			firstEnd, secondEnd := "", ""
			if rule == DuplicateCodeBlocks {
				firstEnd, secondEnd = "    complete();\n", "    verify();\n"
			}
			const header = "class Example {\n"
			base := header + method("create", firstEnd) + "}\n"
			head := header + method("create", firstEnd) + method("update", secondEnd) + "}\n"
			report := pinnedStructuralResult(t, map[string]string{path: base}, map[string]string{path: head}, policy)
			if len(report.Findings) != 1 {
				t.Fatalf("expected verified repetition: %+v", report.Findings)
			}
			finding := report.Findings[0]
			if finding.Publication == nil || !finding.Publication.InlineEligible ||
				len(finding.Related) != 1 || finding.Related[0].Path != path ||
				!strings.Contains(finding.Message, "порядок вызовов") {
				t.Fatalf("expected one recommendation for the shared procedure: %+v", finding)
			}
			if rule == DuplicateCodeBlocks {
				settings.Threshold = 3
				policy.Rules[Java][rule] = settings
				below := pinnedStructuralResult(t, map[string]string{path: base}, map[string]string{path: head}, policy)
				if len(below.Findings) != 0 {
					t.Fatalf("the block is shorter than the configured minimum: %+v", below.Findings)
				}
			}
		})
	}
}

func TestStructurePublicationSkipsUnverifiedJavaSyntax(t *testing.T) {
	const path = "Example.java"
	policy := structurePublicationPolicy(Java, NestedTernaryOperator)
	report := pinnedStructuralResult(t,
		map[string]string{path: "class Example { int update(boolean enabled) { return enabled ?\n"},
		map[string]string{path: "class Example { int update(boolean enabled, boolean cached) { return enabled ? load() : cached ? reuse() : create(); } }\n"},
		policy)
	if report.Status != Partial || len(report.Findings) != 0 {
		t.Fatalf("expected partial coverage without an unverified recommendation, got %+v", report)
	}
}

func TestStructurePublicationAnchorsNewMatcherInExistingRequest(t *testing.T) {
	const path = "Example.java"
	const base = `import org.springframework.test.web.servlet.MockMvc;
import static org.springframework.test.web.servlet.result.MockMvcResultMatchers.*;
import static org.hamcrest.Matchers.*;
import static org.mockito.Mockito.when;
class Example {
  MockMvc client;
  void check(Object request) throws Exception {
    String first = "alpha";
    String other = "beta";
    when(source.read()).thenReturn(response(first, other));
    client.perform(request)
      .andExpect(status().isOk())
      .andExpect(customMatcher())
      .andExpect(content().string(not(containsString(first))))
      .andExpect(jsonPath("$.state").value("ready"));
  }
}
`
	const schema = `      .andExpect(jsonPath("$.state").value("ready"));`
	const newCheck = "      .andExpect(content().string(not(containsString(other))))"
	head := strings.Replace(base, schema, newCheck+"\n"+schema, 1)
	policy := structurePublicationPolicy(Java, MaxCallChainLength)
	report := pinnedStructuralResult(t, map[string]string{path: base}, map[string]string{path: head}, policy)
	if len(report.Findings) != 1 {
		t.Fatalf("expected one chain diagnostic: %+v", report.Findings)
	}
	finding := report.Findings[0]
	if finding.Publication == nil || !finding.Publication.InlineEligible || finding.Range.StartLine != 15 ||
		finding.Range.StartColumn != 18 || len(finding.Related) != 1 || finding.Related[0].Range.StartLine != 11 ||
		finding.Base == nil || *finding.Base != 5 || finding.Head == nil || *finding.Head != 6 {
		t.Fatalf("expected a verified recommendation at the new matcher of the existing request: %+v", finding)
	}
}

func TestStructurePublicationIgnoresImportsAcrossLanguages(t *testing.T) {
	for language, test := range map[Language]struct {
		suffix     string
		header     string
		importLine string
	}{
		Go:         {".go", "package example\n", `import "example.com/module%d"`},
		CSharp:     {".cs", "", "using Shared.Module%d;"},
		Rust:       {".rs", "", "use shared::module%d;"},
		JavaScript: {".js", "", `import "module%d";`},
		TypeScript: {".ts", "", "export interface Type%d { ready: boolean }"},
	} {
		t.Run(string(language), func(t *testing.T) {
			var source strings.Builder
			source.WriteString(test.header)
			for i := range defaultDuplicateCodeBlockLines + 1 {
				fmt.Fprintf(&source, test.importLine, i)
				source.WriteByte('\n')
			}
			first, second := "a"+test.suffix, "b"+test.suffix
			policy := structurePublicationPolicy(language, DuplicateCodeBlocks)
			report := pinnedStructuralResult(t, map[string]string{first: source.String()},
				map[string]string{first: source.String(), second: source.String()}, policy)
			if len(report.Findings) != 0 {
				t.Fatalf("non-executable declarations were treated as a repeated block: %+v", report.Findings)
			}
		})
	}
}

func TestStructurePublicationDoesNotTreatShadowedProxyAsJestSetup(t *testing.T) {
	const path = "example.test.js"
	const setup = "const Proxy = CustomProxy;\n"
	const proxy = "() => new Proxy({}, { get: (object, key) => object[key] ?? (() => null) })"
	first := setup + "jest.mock('module-a', " + proxy + ");\n"
	head := first + "jest.mock('module-b', " + proxy + ");\n"
	report := pinnedStructuralResult(t, map[string]string{path: first}, map[string]string{path: head},
		structurePublicationPolicy(JavaScript, DuplicateMethods))
	if len(report.Findings) != 1 || report.Findings[0].Publication == nil || report.Findings[0].Publication.InlineEligible {
		t.Fatalf("the repeated body should remain diagnostic when the constructor binding is shadowed: %+v", report.Findings)
	}
}

func TestStructurePublicationRecognizesThreeManagedActions(t *testing.T) {
	for language, test := range map[Language]struct {
		path   string
		header string
	}{
		Java:   {"Example.java", "class Example { int choose(boolean ready, boolean retry) {\n"},
		CSharp: {"Example.cs", "class Example { int Choose(bool ready, bool retry) {\n"},
	} {
		t.Run(string(language), func(t *testing.T) {
			policy := structurePublicationPolicy(language, NestedTernaryOperator)
			base := test.header + "  return ready ? load() : stop();\n} }\n"
			head := test.header + "  return ready ? load() : retry ? refresh() : stop();\n} }\n"
			report := pinnedStructuralResult(t, map[string]string{test.path: base}, map[string]string{test.path: head}, policy)
			if len(report.Findings) != 1 || report.Findings[0].Publication == nil || !report.Findings[0].Publication.InlineEligible {
				t.Fatalf("expected three verified actions in the nested choice: %+v", report.Findings)
			}
		})
	}
}
