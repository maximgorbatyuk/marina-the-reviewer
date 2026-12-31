package staticanalysis

import (
	"strings"
	"testing"
)

func TestJavaLiteralScenarioMatchesInputAndObservations(t *testing.T) {
	const head = `class EncoderTest { Encoder encoder; ListAppender<ILoggingEvent> events; Logger logger = LoggerFactory.getLogger(Encoder.class);
    @BeforeEach void capture() { logger.addAppender(events); }
    @Test void hidesPayload() {
        var result = encoder.decode(response(
            """
            status=context marker=violet-orbit
            """));
        assertThat(result.getMessage()).doesNotContain("violet-orbit");
        assertThat(events.list).singleElement().satisfies(event -> {
            assertThat(event.getFormattedMessage()).doesNotContain("violet-orbit");
        });
    }
}`
	const copies = `class OtherTest { String marker = "violet-orbit"; }`
	for _, tc := range []struct {
		name, source string
		wantLines    []int
	}{
		{"input and two observations", head, []int{5, 8, 10}},
		{"different token embedded in input", strings.Replace(head, "marker=violet-orbit", "marker=unrelated-violet-orbit-part", 1), nil},
		{"same marker in an unrelated local", strings.Replace(head, "var result = encoder.decode(response(", "var result = encoder.decode(response(other)); var ignored = pack(response(", 1), nil},
		{"one fixture supplies two markers",
			strings.ReplaceAll(strings.Replace(head, "marker=violet-orbit", "marker=violet-orbit flag=teal-cube", 1),
				"doesNotContain(\"violet-orbit\")", "doesNotContain(\"violet-orbit\", \"teal-cube\")"), []int{5, 8, 10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finding := checkJavaScenario(t, map[string]string{"OtherTest.java": copies,
				"OtherFlagTest.java": `class OtherFlagTest { String marker = "teal-cube"; }`},
				tc.source, tc.wantLines, []string{"violet-orbit", "teal-cube"})
			if len(tc.wantLines) != 0 && (!strings.Contains(finding.Message, "сообщени") || !strings.Contains(finding.Message, "журнал")) {
				t.Fatalf("the advice should name both observations: %q", finding.Message)
			}
			if tc.name == "one fixture supplies two markers" && len(finding.Related) != 4 {
				t.Fatalf("the common recommendation should relate all marker positions and their input: %+v", finding.Related)
			}
		})
	}
}

func TestJavaLiteralScenarioSkipsGenericNumericLogMarkers(t *testing.T) {
	const head = `class RenderTest {
    static final String PAYLOAD = """
            {"destination":"+000 (000) 000", "variant":"2468"}
            """;
    @Test void hidesPayload() {
        var outcome = renderer.decode(response(PAYLOAD));
        assertThat(outcome.getMessage()).doesNotContain("+000 (000) 000", "2468");
        assertThat(events.list).singleElement().satisfies(event -> {
            assertThat(event.getFormattedMessage()).doesNotContain("+000 (000) 000", "2468");
        });
    }
}`
	const copies = `class CounterTest { String first = "2468"; String second = "+000 (000) 000"; }`
	const path = "RenderTest.java"
	findings := literalPublicationFindings(t, map[string]string{"CounterTest.java": copies},
		map[string]string{"CounterTest.java": copies, path: head})
	columns := map[int]bool{}
	for _, finding := range findings {
		if eligible, _ := literalPublicationDecision(t, finding); eligible {
			t.Fatalf("published a generic numeric marker: %+v", finding)
		}
		if finding.Path == path && finding.Range.StartLine == 7 && finding.Head != nil && *finding.Head == 3 {
			columns[finding.Range.StartColumn] = true
		}
	}
	if len(columns) != 2 {
		t.Fatalf("expected frequency measurements for both numeric examples: %+v", findings)
	}
}

func TestJavaLiteralScenarioMatchesExceptionWithEmbeddedMarker(t *testing.T) {
	const head = `class UploadTest { Uploader uploader; ListAppender<ILoggingEvent> events; Logger logger = LoggerFactory.getLogger(Uploader.class);
    @BeforeEach void capture() { logger.addAppender(events); }
    @Test void hidesFailureDetails() {
        var failure = new IllegalArgumentException("upstream refused " + USER + " because of fixed-signal");
        when(client.upload(USER)).thenThrow(failure);
        uploader.upload(USER);
        assertThat(events.list).singleElement().satisfies(event -> {
            assertThat(event.getFormattedMessage()).doesNotContain("fixed-signal");
        });
    }
}`
	const copies = `class OtherTest { String a = "fixed-signal"; String b = "fixed-signal"; }`
	finding := checkJavaScenario(t, map[string]string{"OtherTest.java": copies}, head, []int{4, 8}, []string{"fixed-signal"})
	if !strings.Contains(finding.Message, "исключени") || !strings.Contains(finding.Message, "журнал") {
		t.Fatalf("the advice should name the exception and the log assertion: %q", finding.Message)
	}
	checkJavaScenario(t, map[string]string{"OtherTest.java": copies},
		strings.Replace(head, "thenThrow(failure)", "thenThrow(otherFailure)", 1), nil, []string{"fixed-signal"})
	checkJavaScenario(t, map[string]string{"OtherTest.java": copies},
		strings.Replace(head, "uploader.upload(USER)", "unrelated.clean(USER)", 1), nil, []string{"fixed-signal"})
	checkJavaScenario(t, map[string]string{"OtherTest.java": copies},
		strings.Replace(head, "getLogger(Uploader.class)", "getLogger(Other.class)", 1), nil, []string{"fixed-signal"})
}

func TestJavaLiteralScenarioGroupsChecksOfSharedMarkers(t *testing.T) {
	const head = `class RenderTest { Renderer service; ListAppender<ILoggingEvent> events; Logger logger = LoggerFactory.getLogger(Renderer.class);
    static final String PAYLOAD = "first=lime-sphere second=blue-spoke";
    @BeforeEach void capture() { logger.addAppender(events); }
    @Test void malformed() {
        when(client.render()).thenThrow(new IllegalArgumentException(PAYLOAD));
        service.render();
        assertThat(firstEvent().getFormattedMessage()).doesNotContain("lime-sphere", "blue-spoke");
    }
    @Test void disconnected() {
        when(client.render()).thenThrow(new IllegalStateException(PAYLOAD));
        service.render();
        assertThat(firstEvent().getFormattedMessage()).doesNotContain("lime-sphere", "blue-spoke");
    }
    @Test void recovery() {
        when(client.render()).thenThrow(new IllegalStateException(PAYLOAD)).thenReturn(RECOVERED);
        service.render();
        assertThat(firstEvent().getFormattedMessage()).doesNotContain("lime-sphere", "blue-spoke");
    }
    ILoggingEvent firstEvent() { return events.list.getFirst(); }
}`
	checkJavaScenario(t, nil, head, []int{2, 7, 12, 17}, []string{"lime-sphere", "blue-spoke"})
}

func TestJavaLiteralScenarioBindsRequestAndMockitoExpectations(t *testing.T) {
	const head = `class WidgetTest {
    @Test void checksIdentity() {
        mvc.perform(post(PATH).content(body("fixture-widget"))).andExpect(status().isForbidden());
        mvc.perform(post(PATH).header("mode", WRONG).content(body("fixture-widget"))).andExpect(status().isForbidden());
        verify(registry, never()).find("fixture-widget", OWNER);
        mvc.perform(post(PATH).header("mode", RIGHT).content(body("fixture-widget"))).andExpect(status().isOk());
        verify(registry).find("fixture-widget", OWNER);
    }

    String body(String identity) {
        return """
                {"identity":"%s"}
                """.formatted(identity);
    }
}`
	checkJavaScenario(t, nil, head, []int{3, 4, 5, 6, 7}, []string{"fixture-widget"})
	checkJavaScenario(t, nil,
		strings.ReplaceAll(head, ".content(body(\"fixture-widget\"))", ""), nil, []string{"fixture-widget"})
	checkJavaScenario(t, nil, strings.Replace(head, "verify(registry).find", "verify(notRegistry).find", 1), nil, []string{"fixture-widget"})
	checkJavaScenario(t, nil, strings.Replace(head, "\".formatted(identity)", "\".formatted(defaultIdentity)", 1), nil, []string{"fixture-widget"})
	checkJavaScenario(t, nil, strings.Replace(head, "verify(registry).find(\"fixture-widget\", OWNER);", "if (separate) { verify(registry).find(\"fixture-widget\", OWNER); }", 1), nil, []string{"fixture-widget"})
}

func TestJavaLiteralScenarioRequiresProvenIterationBody(t *testing.T) {
	const head = `class ControllerTest {
    @ParameterizedTest
    @MethodSource("samples")
    void rejectsMalformedValue(String route, String value) {
        mvc.perform(post(route).content(body(DEFAULT, value)))
             .andExpect(status().isBadRequest())
             .andExpect(content().string(not(containsString("bent-glyph"))));
    }
    static Stream<Arguments> samples() {
        return Stream.of(FIRST, SECOND).flatMap(route -> Stream.of(
            Arguments.of(route, null), Arguments.of(route, ""), Arguments.of(route, "  "),
            Arguments.of(route, "bent-glyph"), Arguments.of(route, "split-glyph")));
    }
    String body(String stable, String candidate) {
        var data = mapper.createObjectNode().put("stable", stable);
        if (candidate != null) {
            data.put("sample", candidate);
        }
        return data.toString();
    }
}`
	const copies = `class HelperTest { String a = "bent-glyph"; }`
	for _, tc := range []struct {
		name, source string
		wantLines    []int
	}{
		{"different input attached to response", head, []int{5, 7, 12, 17}},
		{"the alternative contains the fixed marker", strings.Replace(head, "split-glyph", "bent-glyph-extra", 1), []int{5, 7, 12, 17}},
		{"trimmed alternative has no content", strings.Replace(head, "split-glyph", "\\t  ", 1), nil},
		{"unused body builder result", strings.Replace(head, ".content(body(DEFAULT, value))", ".content(body(DEFAULT, other))", 1), nil},
		{"body field uses another value", strings.Replace(head, "data.put(\"sample\", candidate)", "data.put(\"sample\", stable)", 1), nil},
		{"body field normalizes the value", strings.Replace(head, "data.put(\"sample\", candidate)", "data.put(\"sample\", candidate.trim())", 1), nil},
		{"helper returns another object", strings.Replace(head, "return data.toString()", "return other.toString()", 1), nil},
		{"helper overwrites the value", strings.Replace(head, "return data.toString()", "data.put(\"sample\", stable); return data.toString()", 1), nil},
		{"check is attached to a different response", strings.Replace(head, ".andExpect(status().isBadRequest())", ".andExpect(status().isBadRequest()); otherResponse", 1), nil},
		{"source supplies the marker in another column", strings.Replace(head, "Arguments.of(route, \"bent-glyph\")", "Arguments.of(\"bent-glyph\", route)", 1), nil},
		{"unknown method source", strings.Replace(head, "@MethodSource(\"samples\")", "@MethodSource(\"missing\")", 1), nil},
		{"helper condition excludes the alternative", strings.Replace(head, "candidate != null", "candidate.equals(\"bent-glyph\")", 1), nil},
		{"response already checks the actual parameter", strings.Replace(head, "containsString(\"bent-glyph\"))));", "containsString(\"bent-glyph\"))))\n             .andExpect(content().string(not(containsString(value))));", 1), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			finding := checkJavaScenario(t, map[string]string{"HelperTest.java": copies}, tc.source, tc.wantLines, []string{"bent-glyph", "split-glyph"})
			if len(tc.wantLines) > 0 && strings.Contains(finding.Message, "пройдёт") != (tc.name == "different input attached to response") {
				t.Fatalf("the advice does not describe whether the fixed substring detects the alternate input: %q", finding.Message)
			}
		})
	}
}

func checkJavaScenario(t *testing.T, companion map[string]string, source string, wantLines []int, markerValues []string) Finding {
	t.Helper()
	const path = "ScenarioTest.java"
	head := map[string]string{path: source}
	for name, other := range companion {
		head[name] = other
	}
	var selected []Finding
	for _, finding := range literalPublicationFindings(t, companion, head) {
		if ok, _ := literalPublicationDecision(t, finding); ok {
			selected = append(selected, finding)
		}
	}
	if len(wantLines) == 0 {
		if len(selected) != 0 {
			t.Fatalf("published unverified fixture relation: %+v", selected)
		}
		return Finding{}
	}
	if len(selected) != 1 {
		t.Fatalf("expected one fixture recommendation, got %+v", selected)
	}
	finding := selected[0]
	if finding.Path != path || !strings.Contains(strings.ToLower(finding.Message), "провер") {
		t.Fatalf("unexpected fixture recommendation: %+v", finding)
	}
	for _, value := range markerValues {
		if strings.Contains(finding.Message, value) {
			t.Fatalf("marker appeared in a recommendation: %q", finding.Message)
		}
	}
	seen := map[int]bool{finding.Range.StartLine: true}
	for _, location := range finding.Related {
		if location.Path != path {
			t.Fatalf("unrelated source in the recommendation: %+v", location)
		}
		seen[location.Range.StartLine] = true
	}
	for _, line := range wantLines {
		if !seen[line] {
			t.Errorf("line %d absent from the fixture evidence: %+v", line, finding)
		}
	}
	return finding
}
