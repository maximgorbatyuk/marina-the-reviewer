package staticanalysis

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestLiteralPublicationRequiresChangedEvidence(t *testing.T) {
	const logger = `class Audit {
    void run() {
        sink.write("batch complete");
        sink.write("batch complete");
    }
}`
	for _, tc := range []struct {
		name          string
		before, after map[string]string
	}{
		{
			"profile comparison moved into catch",
			map[string]string{"Audit.java": strings.Replace(logger, "void run() {", "void run() { if (profile.equals(\"active\")) close();", 1),
				"AuditTest.java": `class AuditTest { void old() { setMode("active"); setMode("active"); } }`},
			map[string]string{"Audit.java": strings.Replace(logger, "void run() {", "void run() { try { open(); } catch (Exception ignored) { if (\"active\".equals(profile)) close(); }", 1),
				"AuditTest.java": `class AuditTest { void old() { setMode("active"); setMode("active"); } void added() { assertEquals("active", mode()); } }`},
		},
		{
			"existing text passed to an extracted helper",
			map[string]string{"Audit.java": strings.Replace(logger, "    }", `        throw new Error("invalid size"); `+"\n    }", 1),
				"Others.java": `class Others { String a = "invalid size"; String b = "invalid size"; }`},
			map[string]string{"Audit.java": strings.Replace(logger, "    }", `        throw invalid("invalid size"); `+"\n    }\n    Error invalid(String detail) { return new Error(detail); }", 1),
				"Others.java": `class Others { String a = "invalid size"; String b = "invalid size"; }`},
		},
		{
			"unchanged branch next to an inserted branch",
			map[string]string{"Audit.java": strings.Replace(logger, "        sink.write", `        if (enabled) fail("batch complete");`+"\n        sink.write", 1)},
			map[string]string{"Audit.java": strings.Replace(logger, "        sink.write", `        if (recent) fail("new condition");`+"\n"+`        if (enabled) fail("batch complete");`+"\n        sink.write", 1),
				"Unrelated.java": `class Unrelated { String status = "batch complete"; }`},
		},
		{
			"unchanged map key next to a new value",
			map[string]string{"Audit.java": `class Audit {
    void run() {
        put("status", response);
    }
    void other() { unrelated.set("status"); }
}`},
			map[string]string{"Audit.java": `class Audit {
    void run() {
        if (added) put("field", "status");
        put("status", response);
    }
    void other() { unrelated.set("status"); }
}`},
		},
		{
			"typescript status moved between components",
			map[string]string{"first.tsx": `export function First() { return <Panel status="pending" />; }`, "other.tsx": `export const a = "pending"; export const b = "pending";`},
			map[string]string{"second.tsx": `export function Second() { return <Panel status="pending" extra={true} />; }`, "other.tsx": `export const a = "pending"; export const b = "pending";`},
		},
		{
			"annotation value extracted to a constant",
			map[string]string{"Client.java": `@Service(name = "shipping") interface Client { } class Other { String a = "shipping"; String b = "shipping"; }`},
			map[string]string{"Client.java": `@Service(name = Client.SERVICE) interface Client { String SERVICE = "shipping"; } class Other { String a = "shipping"; String b = "shipping"; }`},
		},
		{
			"other annotation argument changed",
			map[string]string{"Client.java": `interface Client { @Request(path = "/old", format = "application/json") void send(); } class Other { String a = "application/json"; String b = "application/json"; }`},
			map[string]string{"Client.java": `interface Client { @Request(path = Routes.NEW_PATH, format = "application/json") void send(); } class Other { String a = "application/json"; String b = "application/json"; }`},
		},
		{
			"existing format shifted by another condition",
			map[string]string{"Audit.java": strings.Replace(logger, "        sink.write", `        format("safe mask %s", value);`+"\n"+`        format("safe mask %s", old);`+"\n"+`        format("safe mask %s", fallback);`+"\n        sink.write", 1)},
			map[string]string{"Audit.java": strings.Replace(logger, "        sink.write", `        if (wasChanged) initialize();`+"\n"+`        format("safe mask %s", value);`+"\n"+`        format("safe mask %s", old);`+"\n"+`        format("safe mask %s", fallback);`+"\n        sink.write", 1),
				"Unrelated.java": `class Unrelated { String format = "safe mask %s"; }`},
		},
		{
			"assertion unchanged when new fixtures use its value",
			map[string]string{"AuditTest.java": `class AuditTest {
    @Test void run() {
        Audit a = runAudit();
        assertEquals("stable key", a.state());
    }
}`},
			map[string]string{"AuditTest.java": `class AuditTest {
    @ValueSource(strings = {"stable key", "other key"})
    @ParameterizedTest void run(String subject) {
        log(subject);
        Audit a = runAudit();
        assertEquals("stable key", a.state());
    }
    @Test void isolated() { when(collaborator.sync("stable key")).thenReturn(null); }
}`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			findings := literalPublicationFindings(t, tc.before, tc.after)
			if len(findings) == 0 {
				t.Fatal("expected a retained measurement")
			}
			for _, finding := range findings {
				if eligible, _ := literalPublicationDecision(t, finding); eligible {
					t.Errorf("published unrelated or unchanged target at %+v", finding.Range)
				}
			}
		})
	}
}

func TestLiteralPublicationGroupsByMeaning(t *testing.T) {
	const test = "AuditTest.java"
	const main = "Audit.java"
	const base = `class AuditTest { Audit audit; Audit other;
    @BeforeEach void init() { ReflectionTestUtils.setField(audit, "auditMode", initial); }
}`
	const head = `class AuditTest { Audit audit; Audit other;
    @BeforeEach void init() { ReflectionTestUtils.setField(audit, "auditMode", initial); }
    @Test void first() { ReflectionTestUtils.setField(audit, "auditMode", strict); }
    @Test void second() { ReflectionTestUtils.setField(audit, "auditMode", permissive); }
    @Test void other() { ReflectionTestUtils.setField(other, "auditMode", permissive); }
}`
	findings := literalPublicationFindings(t, map[string]string{test: base},
		map[string]string{test: head, main: `class Audit { String value = "auditMode"; }`})
	var eligible []Finding
	for _, finding := range findings {
		if ok, _ := literalPublicationDecision(t, finding); ok {
			eligible = append(eligible, finding)
		}
	}
	if len(eligible) != 1 {
		t.Fatalf("expected one recommendation for the same target object, got %d", len(eligible))
	}
	finding := eligible[0]
	if finding.Path != test || finding.Range.StartLine != 3 || finding.Range.StartColumn != 62 ||
		finding.Head == nil || *finding.Head != 5 || len(finding.Related) != 2 {
		t.Fatalf("unexpected recommendation: %+v", finding)
	}
	for _, other := range finding.Related {
		if other.Path != test || other.Range.StartLine != 2 && other.Range.StartLine != 4 {
			t.Errorf("unrelated evidence at %+v", other)
		}
	}
	if strings.Contains(finding.Message, "auditMode") || !strings.Contains(finding.Message, "пол") {
		t.Fatalf("expected a safe recommendation in Russian, got %q", finding.Message)
	}
}

func TestLiteralPublicationDistinguishesNewUseFromUnrelatedRemoval(t *testing.T) {
	const oldDecoder = `class Decoder {
    void read(Map input) {
        if (input.get("stateKey") != null) {
            input.clear();
        }
    }
}`
	const newDecoder = `class Decoder {
    void read(Map input) {
        if (input.get("stateKey") != null) {
            input.put("stateKey", state);
        }
    }
}`
	const independentTest = `class DecoderTest { @Test void contract() { assertEquals("stateKey", field()); } }`
	findings := literalPublicationFindings(t,
		map[string]string{"Decoder.java": oldDecoder, "DecoderTest.java": independentTest,
			"Unrelated.java": `class Unrelated { String label = "stateKey"; }`},
		map[string]string{"Decoder.java": newDecoder, "DecoderTest.java": independentTest})
	if len(findings) != 1 {
		t.Fatalf("expected the changed use, got %+v", findings)
	}
	finding := findings[0]
	if eligible, _ := literalPublicationDecision(t, finding); !eligible || finding.Delta == nil || *finding.Delta != 0 ||
		finding.Range.StartLine != 4 || len(finding.Related) != 1 || finding.Related[0].Range.StartLine != 3 {
		t.Fatalf("expected a new related use with a stable repository count: %+v", finding)
	}
}

func TestLiteralPublicationKeepsMeasurementGroupWhenRelatedEvidenceDiffers(t *testing.T) {
	const unrelated = `class Other { String label = "auditMode"; }`
	const test = `class FixtureTest { Config config;
    @BeforeEach void init() { ReflectionTestUtils.setField(config, "auditMode", initial); }
    @Test void first() { ReflectionTestUtils.setField(config, "auditMode", strict); }
    @Test void second() { ReflectionTestUtils.setField(config, "auditMode", permissive); }
}`
	result := pinnedStructuralResult(t, map[string]string{"Other.java": unrelated},
		map[string]string{"Other.java": unrelated, "FixtureTest.java": test}, DefaultPolicy())
	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var restored Result
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatal(err)
	}
	groups := restored.StringDuplicateGroups()
	if len(groups) != 1 || groups[0].Occurrences != 4 || len(groups[0].Locations) != 4 {
		t.Fatalf("stored measurement group changed: %+v", groups)
	}
	for _, finding := range restored.Findings {
		if finding.RuleID != DuplicateStringLiterals || !finding.Publication.InlineEligible {
			continue
		}
		if finding.StringDuplicateAnchor == nil || finding.StringDuplicateAnchor.Path != "Other.java" {
			t.Fatalf("measurement anchor was lost: %+v", finding)
		}
		for _, related := range finding.Related {
			if related.Path != "FixtureTest.java" {
				t.Fatalf("unrelated measurement companion in recommendation: %+v", related)
			}
		}
		return
	}
	t.Fatal("expected a reflection recommendation")
}

func TestLiteralPublicationDistinguishesSeparateSetupFromStateChangesWithinTest(t *testing.T) {
	const header = `class FixtureTest { Config config;
    @BeforeEach void init() { ReflectionTestUtils.setField(config, "auditMode", initial); }
`
	const independent = `    @Test void first() { ReflectionTestUtils.setField(config, "auditMode", strict); }
`
	const transitions = `    @Test void first() {
        ReflectionTestUtils.setField(config, "auditMode", disabled);
        checkDisabled();
        ReflectionTestUtils.setField(config, "auditMode", enabled);
        checkEnabled();
    }
`
	const added = `    @Test void second() { ReflectionTestUtils.setField(config, "auditMode", permissive); }
`
	for _, tc := range []struct {
		name, older string
		eligible    bool
	}{{"separate overrides", independent, true}, {"state changes within a test", transitions, false}} {
		t.Run(tc.name, func(t *testing.T) {
			base := header + tc.older
			findings := literalPublicationFindings(t, map[string]string{"FixtureTest.java": base + "}"},
				map[string]string{"FixtureTest.java": base + added + "}"})
			if len(findings) != 1 {
				t.Fatalf("expected one measured new occurrence: %+v", findings)
			}
			if eligible, _ := literalPublicationDecision(t, findings[0]); eligible != tc.eligible {
				t.Fatalf("unexpected decision for the new setup: %+v", findings[0])
			}
		})
	}
}

func TestLiteralPublicationKeepsIndependentReadOperations(t *testing.T) {
	const main = `class Audit { Map metadata;
    void classify(Map input) {
        if (input.get("stateKey") != null) {
            input.put("stateKey", getState());
        }
    }
    void inspect(Map unrelated) { unrelated.get("stateKey"); }
    void further() { metadata.get("stateKey"); }
    void current() { metadata.get("stateKey"); }
}`
	const tests = `class AuditTest { @Test void checksPublicContract() { assertEquals("stateKey", key()); } }`
	findings := literalPublicationFindings(t, nil, map[string]string{"Audit.java": main, "AuditTest.java": tests})
	var eligible []Finding
	for _, finding := range findings {
		if ok, _ := literalPublicationDecision(t, finding); ok {
			eligible = append(eligible, finding)
		}
	}
	if len(eligible) != 2 {
		t.Fatalf("expected distinct read/write and repeated-read improvements, got %+v", eligible)
	}
	for _, finding := range eligible {
		for _, related := range finding.Related {
			if related.Path != "Audit.java" || related.Range.StartLine == 7 {
				t.Errorf("unconfirmed relation: %+v", related)
			}
		}
	}
}

func TestJavaLiteralPublicationProvesActionableConnections(t *testing.T) {
	const runnerSetup = `new ApplicationContextRunner()
            .withUserConfiguration(Config.class)
            .withPropertyValues("service.url=http://localhost:" + server.port() + "/sample")
            .run(context -> check(context));`
	const setupTests = `class SetupTest {
    @Test void first() { ` + runnerSetup + ` }
    @Test void second() { ` + runnerSetup + ` }
}`
	const exceptionWriter = `class Failure extends ApiException {
    Failure() { super(Status.INVALID, "bad input", Code.MALFORMED, Map.of("errorKey", 2)); }
}`
	const decoder = `class Decoder {
    boolean read(String body) {
        var parsed = READER.readTree(body);
        return parsed.path("errorKey").isInt();
    }
    Throwable decode(Response response) { if (read(response.body())) { return new Failure(); } return null; }
}`
	const client = `import org.springframework.cloud.openfeign.FeignClient;
@FeignClient("catalog") interface Client {
    void notify(@RequestParam("eventType") String event);
}`
	const gate = `import feign.codec.ErrorDecoder;
class Decoder implements ErrorDecoder {
    static final String KEY = "Client#notify(String)";
    Throwable decode(String methodKey, Request request) {
        if (!KEY.equals(methodKey)) return null;
        return error(request.queries().getOrDefault("eventType", List.of()));
    }
}`
	for _, tc := range []struct {
		name, message       string
		after               map[string]string
		includeRelatedPaths []string
	}{
		{"decoder and constructed response", javaSchemaExceptionMessage,
			map[string]string{"Decoder.java": decoder, "Failure.java": exceptionWriter,
				"DecoderTest.java": `class DecoderTest { @Test void contract() { assertEquals("errorKey", sample()); } }`},
			[]string{"Failure.java"}},
		{"unused response type", "",
			map[string]string{"Decoder.java": strings.ReplaceAll(decoder, "new Failure()", "new OtherFailure()"), "Failure.java": exceptionWriter,
				"DecoderTest.java": `class DecoderTest { @Test void contract() { assertEquals("errorKey", sample()); } }`}, nil},
		{"response type is created outside the matching check", "",
			map[string]string{"Decoder.java": strings.ReplaceAll(decoder, "if (read(response.body()))", "if (other(response.body()))"), "Failure.java": exceptionWriter,
				"DecoderTest.java": `class DecoderTest { @Test void contract() { assertEquals("errorKey", sample()); } }`}, nil},
		{"fallback writes", javaMapFallbackMessage, map[string]string{"Decoder.java": `class Decoder {
    void recover(Map details) {
        try { classify(); } catch (Exception ex) { details.put("statusCode", FALLBACK); }
        if (empty()) { details.put("statusCode", FALLBACK); }
    }
}
class Usage { String value = "statusCode"; }`}, []string{"Decoder.java"}},
		{"same error contract", javaErrorDetailMessage, map[string]string{
			"First.java":  `class First { void parse() { throw new ApiException(Status.REJECTED, "first", Code.INVALID, Map.of("field", "payload")); } }`,
			"Second.java": `class Second { void adapt() { throw new ApiException(Status.REJECTED, "second", Code.INVALID, Map.of("field", "payload")); } }`,
			"Other.java":  `class Other { String x = "payload"; String y = "field"; }`}, []string{"Second.java"}},
		{"reader of one named request parameter", javaQueryParameterMessage,
			map[string]string{"Client.java": client, "Decoder.java": gate, "Other.java": `class Other { String name = "eventType"; }`},
			[]string{"Client.java"}},
		{"request parameter belongs to another method", "",
			map[string]string{"Client.java": strings.Replace(client, "notify(", "archive(", 1), "Decoder.java": gate,
				"Other.java": `class Other { String name = "eventType"; }`}, nil},
		{"request parameter belongs to another overload", "",
			map[string]string{"Client.java": strings.Replace(client, `void notify(@RequestParam("eventType") String event);`,
				`void notify(String withoutParameter); void notify(@RequestParam("eventType") long event);`, 1), "Decoder.java": gate,
				"Other.java": `class Other { String name = "eventType"; }`}, nil},
		{"independent signature test contract", javaSignatureTestMessage, map[string]string{
			"Client.java": client, "Decoder.java": gate, "DecoderTest.java": `class DecoderTest { Decoder decoder;
    @ValueSource(strings = {"Client#notify(String)"}) @ParameterizedTest void supported(String key) { decoder.decode(key, sample()); }
    @Test void unsupported() { decoder.decode("Client#notify(String)", other()); }
}`}, []string{"DecoderTest.java"}},
		{"full client setup", javaRunnerURLMessage, map[string]string{"SetupTest.java": setupTests,
			"Other.java": `class Other { String host = "service.url=http://localhost:"; }`}, []string{"SetupTest.java"}},
		{"intentional cleanup already present", "", map[string]string{"ConfigTest.java": `class ConfigTest { Config config;
    @Test void first() { ReflectionTestUtils.setField(config, "retryLimit", 2); }
    @Test void second() { ReflectionTestUtils.setField(config, "retryLimit", 3); }
    @AfterEach void reset() { ReflectionTestUtils.setField(config, "retryLimit", original); }
}`}, nil},
		{"local reflection lifecycle", javaReflectionLifecycleMessage, map[string]string{"ConfigTest.java": `class ConfigTest {
    @Test void replacesSetting() {
        Config config = makeConfig();
        var original = ReflectionTestUtils.getField(config, "retryLimit");
        ReflectionTestUtils.setField(config, "retryLimit", 2);
        try { check(config); } finally { ReflectionTestUtils.setField(config, "retryLimit", original); }
    }
}`}, []string{"ConfigTest.java"}},
		{"independent local targets with the same name", "", map[string]string{"ConfigTest.java": `class ConfigTest {
    @Test void first() { Config config = firstConfig(); ReflectionTestUtils.setField(config, "retryLimit", 2); }
    @Test void second() { Config config = secondConfig(); ReflectionTestUtils.setField(config, "retryLimit", 3); }
    @Test void third() { Config config = thirdConfig(); ReflectionTestUtils.setField(config, "retryLimit", 4); }
}`}, nil},
		{"linked access and lookup operation", javaOperationMessage, map[string]string{
			"Access.java": `class Access {
    static boolean find(String ref, String action) { return true; }
    boolean check(String ref) { find(ref, "replace-record"); return decide(ref, "replace-record"); }
}`,
			"Writer.java": `class Writer { boolean write(String ref) { return Access.find(ref, "replace-record"); } }`}, []string{"Writer.java"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var selected []Finding
			for _, finding := range literalPublicationFindings(t, nil, tc.after) {
				if eligible, _ := literalPublicationDecision(t, finding); eligible {
					selected = append(selected, finding)
				}
			}
			if tc.message == "" {
				if len(selected) != 0 {
					t.Fatalf("unproved connection selected: %+v", selected)
				}
				return
			}
			for _, finding := range selected {
				if finding.Message != tc.message {
					continue
				}
				for _, path := range tc.includeRelatedPaths {
					found := false
					for _, location := range finding.Related {
						found = found || path == location.Path
					}
					if !found {
						t.Errorf("expected confirmed related source %s in %+v", path, finding.Related)
					}
				}
				return
			}
			t.Fatalf("expected %q, got %+v", tc.message, selected)
		})
	}
}

func literalPublicationFindings(t *testing.T, before, after map[string]string) []Finding {
	t.Helper()
	result := pinnedStructuralResult(t, before, after, DefaultPolicy())
	var findings []Finding
	for _, finding := range result.Findings {
		if finding.RuleID == DuplicateStringLiterals {
			findings = append(findings, finding)
		}
	}
	return findings
}

func literalPublicationDecision(t *testing.T, finding Finding) (bool, string) {
	t.Helper()
	if finding.Publication == nil {
		t.Fatalf("missing literal publication decision: %+v", finding)
	}
	if finding.Publication.InlineEligible == (finding.Publication.SuppressionReason != "") {
		t.Fatalf("inconsistent literal publication decision: %+v", finding.Publication)
	}
	return finding.Publication.InlineEligible, finding.Publication.SuppressionReason
}
