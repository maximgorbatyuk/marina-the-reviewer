package ai

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
)

func TestStreamingReasoningArrivesBeforeCompletion(t *testing.T) {
	received := make(chan string, 1)
	release := make(chan struct{})
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thinking about this review\"}}]}\n\n")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
		<-release
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"findings\\\":[]}\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer s.Close()
	input := request()
	input.OnReasoning = func(value string) { received <- value }
	finished := make(chan error, 1)
	go func() { _, err := Complete(context.Background(), provider(s.URL, true), "", input); finished <- err }()
	select {
	case preview := <-received:
		if preview != "thinking about this review" {
			close(release)
			t.Fatalf("unexpected live preview: %q", preview)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("reasoning was not delivered during the response")
	}
	close(release)
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
}

func TestStreamingReasoningRedactsSecretsAcrossEvents(t *testing.T) {
	stream := "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"before sec\"}}]}\n\n" +
		"data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"ret after\"}}]}\n\n"
	var output strings.Builder
	raw, err := readObservedStream(strings.NewReader(stream), map[string]string{"token": "secret"}, func(value string) { output.WriteString(value) })
	if err != nil || string(raw) != stream || output.String() != "before [REDACTED] after" {
		t.Fatalf("output %q raw %q err %v", output.String(), raw, err)
	}
}

func TestReasoningPreviewStopsAndRedacts(t *testing.T) {
	for _, tc := range []struct {
		name, first, second, boundary, want string
		fail                                bool
	}{
		{name: "escaped", first: "before sec", second: `\u0072et after`, want: "before [REDACTED] after"},
		{name: "control", first: "before sec\x1b[", second: "31mret after", want: "before [REDACTED] after"},
		{name: "overlap", first: "before secret", second: "-long after", want: "before [REDACTED] after"},
		{name: "done", first: "before ", second: "after", boundary: "data: [DONE]\n", want: "before "},
		{name: "invalid", first: "before ", second: "after", boundary: "data: {\n", want: "before "},
		{name: "error", first: "before sec", fail: true, want: "before "},
		{name: "incomplete EOF", first: "before sec", want: "before "},
		{name: "incomplete DONE", first: "before sec", boundary: "data: [DONE]\n", want: "before "},
		{name: "absent", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := reasoningEvent(tc.first) + tc.boundary + reasoningEvent(tc.second)
			split := len(stream) / 3
			reader := io.MultiReader(strings.NewReader(stream[:split]), strings.NewReader(stream[split:]))
			if tc.fail {
				reader = io.MultiReader(reader, brokenBody{})
			}
			var observed strings.Builder
			raw, err := readObservedStream(reader, map[string]string{"short": "secret", "long": "secret-long"}, func(s string) { observed.WriteString(s) })
			if (err != nil) != tc.fail || string(raw) != stream || observed.String() != tc.want {
				t.Fatalf("preview %q want %q, body preserved %t, error %v", observed.String(), tc.want, string(raw) == stream, err)
			}
		})
	}
}

type brokenBody struct{}

func (brokenBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func reasoningEvent(text string) string {
	encoded, _ := json.Marshal(text)
	return `data: {"choices":[{"delta":{"reasoning_content":` + string(encoded) + "}}]}\n"
}

func TestSplitStreamCredentialsAreRemovedBeforeRetention(t *testing.T) {
	for _, valid := range []bool{false, true} {
		t.Run(strconv.FormatBool(valid), func(t *testing.T) {
			stream := reasoningEvent("sensitive-fragment-one") + reasoningEvent("sensitive-fragment-two")
			if valid {
				stream += "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"findings\\\":[]}\"},\"finish_reason\":\"stop\"}]}\n"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, stream)
			}))
			defer server.Close()
			result, err := Complete(t.Context(), provider(server.URL, true), "sensitive-fragment-onesensitive-fragment-two", request())
			if (err == nil) != valid {
				t.Fatalf("provider validation changed: %v", err)
			}
			for _, retained := range []string{result.ResponsePayload, result.RawResponse} {
				if strings.Contains(retained, "sensitive-fragment") {
					t.Fatal("retained response contains credential fragments")
				}
			}
			if result.ResponsePayload == "" || result.ResponsePayloadTruncated {
				t.Fatal("response retention metadata changed")
			}
		})
	}
}

var schema = json.RawMessage(`{"type":"object","additionalProperties":false,"required":["findings"],"properties":{"findings":{"type":"array"}}}`)

func provider(url string, stream bool) config.ProviderSnapshot {
	return config.ProviderSnapshot{Name: "test", Profile: config.Profile{BaseURL: url + "/v1", Model: "model", ContextLength: 16000, TimeoutSeconds: 5, ResponseFormat: "json_object", OutputTokenParameter: "max_completion_tokens", Stream: stream}}
}

func TestHTTPErrorResponsePayloadIsCompleteUnlessTransportFails(t *testing.T) {
	for status, code := range map[int]string{401: "authentication", 429: "rate_limit", 503: "server_error"} {
		for _, tc := range []struct {
			name, body string
			incomplete bool
			truncated  bool
		}{
			{name: "complete", body: "complete body"},
			{name: "unexpected-eof", body: "partial body", incomplete: true, truncated: true},
			{name: "large-body", body: strings.Repeat("x", 65537)},
		} {
			t.Run(strconv.Itoa(status)+"/"+tc.name, func(t *testing.T) {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if tc.incomplete {
						w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+1))
					}
					w.WriteHeader(status)
					_, _ = w.Write([]byte(tc.body))
				}))
				defer server.Close()
				result, err := Complete(context.Background(), provider(server.URL, false), "", request())
				var failure *Error
				if !errors.As(err, &failure) || failure.Code != code || failure.Status != status {
					t.Fatalf("wrong HTTP error: %v", err)
				}
				if result.ResponsePayloadTruncated != tc.truncated || result.ResponsePayload != tc.body || result.RawResponse != result.ResponsePayload {
					t.Fatal("HTTP error payload has the wrong content or truncation flag")
				}
			})
		}
	}
}
func request() Request {
	return Request{SystemPrompt: "review", UserPrompt: "code", Schema: schema, MaximumOutputTokens: 1000}
}
func TestJSONModePayloadAndUsage(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer token" {
			t.Error("wrong request")
		}
		var body map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["max_completion_tokens"]) != "1000" {
			t.Error("wrong output limit")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"findings\":[]}"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":4,"total_tokens":16}}`))
	}))
	defer s.Close()
	result, err := Complete(context.Background(), provider(s.URL, false), "token", request())
	if err != nil {
		t.Fatal(err)
	}
	if result.FinishReason != "stop" || result.Usage.TotalTokens == nil || *result.Usage.TotalTokens != 16 {
		t.Fatalf("result %+v", result)
	}
}
func TestQwenTokenPlanAutoOmitsTemperature(t *testing.T) {
	for _, tc := range []struct {
		name, baseURL, model string
		wantTemperature      bool
	}{
		{"QwenCloud auto", "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1", "auto", false},
		{"Alibaba Cloud auto", "https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", "auto", false},
		{"QwenCloud explicit model", "https://token-plan.maas.qwencloudapi.com/compatible-mode/v1", "qwen3.8-flash", true},
		{"Other auto model", "https://token-plan.maas.qwencloudapi.com.example.com/v1", "auto", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := provider(tc.baseURL, false)
			p.Profile.BaseURL = tc.baseURL
			p.Profile.Model = tc.model
			p.Profile.ResponseFormat = "json_schema"
			input := request()
			var payload []byte
			input.OnPrepared = func(_ string, body []byte) error {
				payload = body
				return errors.New("stop before the HTTP request")
			}
			_, _ = Complete(context.Background(), p, "", input)
			var body map[string]json.RawMessage
			if err := json.Unmarshal(payload, &body); err != nil {
				t.Fatalf("read request payload: %v", err)
			}
			if string(body["model"]) != strconv.Quote(tc.model) {
				t.Errorf("model = %s, want %q", body["model"], tc.model)
			}
			value, present := body["temperature"]
			if present != tc.wantTemperature || present && string(value) != "0" {
				t.Errorf("temperature = %s, present = %t, want present = %t", value, present, tc.wantTemperature)
			}
		})
	}
}

func TestSSEReassemblesOutputAndRejectsMissingFinish(t *testing.T) {
	for _, finished := range []bool{true, false} {
		t.Run(map[bool]string{true: "complete", false: "incomplete"}[finished], func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"findings\\\":[] }\"}}]}\n\n"))
				if finished {
					_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
				}
			}))
			defer s.Close()
			_, err := Complete(context.Background(), provider(s.URL, true), "", request())
			if (err == nil) != finished {
				t.Fatalf("finished %v: %v", finished, err)
			}
		})
	}
}
func TestStatusErrorsAreSafeAndClassified(t *testing.T) {
	for status, want := range map[int]string{401: "authentication", 429: "rate_limit", 503: "server_error"} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte("do not leak token"))
		}))
		_, err := Complete(context.Background(), provider(s.URL, false), "token", request())
		s.Close()
		var e *Error
		if !errors.As(err, &e) || e.Code != want {
			t.Fatalf("status %d: %v", status, err)
		}
		if e.Message == "do not leak token" {
			t.Fatal("leaked body")
		}
	}
}
func TestSchemaInvalidOutputIsNotTransportSuccess(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"{\"unknown\":true}"},"finish_reason":"stop"}]}`))
	}))
	defer s.Close()
	_, err := Complete(context.Background(), provider(s.URL, false), "", request())
	var e *Error
	if !errors.As(err, &e) || e.Code != "invalid_output" {
		t.Fatalf("error: %v", err)
	}
}

func TestMalformedEnvelopeAndInterruptedStreamKeepDiagnosticText(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(map[bool]string{false: "envelope", true: "stream"}[streaming], func(t *testing.T) {
			body := `{"broken":`
			if streaming {
				body = "data: {\"choices\":[{\"delta\":{\"content\":\"partial-text\"}}]}\n\n"
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if streaming {
					w.Header().Set("Content-Type", "text/event-stream")
				}
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			result, err := Complete(context.Background(), provider(server.URL, streaming), "", request())
			if err == nil || result.ResponsePayload != body || result.RawResponse != body || streaming && result.RawOutput != "partial-text" {
				t.Fatalf("lost diagnostic: %+v %v", result, err)
			}
		})
	}
}

func TestRequestDeadlineDuringResponseBodyIsTimeout(t *testing.T) {
	streamed := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"private-reasoning\",\"content\":\"partial-output\"}}]}\n\n"))
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("test response writer does not support flushing")
			return
		}
		flusher.Flush()
		close(streamed)
		<-r.Context().Done()
	}))
	defer server.Close()
	snapshot := provider(server.URL, true)
	snapshot.Profile.TimeoutSeconds = 1
	result, err := Complete(context.Background(), snapshot, "", request())
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "timeout" || !IsRetryable(err) {
		t.Fatalf("wrong body deadline error: %v", err)
	}
	select {
	case <-streamed:
	default:
		t.Fatal("request timed out before its response body started")
	}
	if result.RawOutput != "partial-output" || result.ResponsePayload == "" || !result.ResponsePayloadTruncated {
		t.Fatal("timeout lost its partial response diagnostic")
	}
	for _, detail := range []string{"timeout 1s", "received ", "content 14 bytes", "reasoning 17 bytes", "terminal finish reason absent"} {
		if !strings.Contains(failure.Message, detail) {
			t.Fatalf("timeout has no %q diagnostic: %s", detail, failure.Message)
		}
	}
	if strings.Contains(failure.Message, "partial-output") || strings.Contains(failure.Message, "private-reasoning") {
		t.Fatal("timeout diagnostic contains provider text")
	}
	if result.Elapsed <= 0 {
		t.Fatal("timeout has no elapsed duration")
	}
}

func TestRequestDeadlineBeforeHeadersReportsResponseWasNotStarted(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, request *http.Request) {
		_, _ = io.Copy(io.Discard, request.Body)
		<-request.Context().Done()
	}))
	defer server.Close()
	snapshot := provider(server.URL, false)
	snapshot.Profile.TimeoutSeconds = 1
	response, err := Complete(context.Background(), snapshot, "", request())
	var failure *Error
	if !errors.As(err, &failure) || failure.Code != "timeout" || !strings.Contains(failure.Message, "no response headers") || !strings.Contains(failure.Message, "timeout 1s") {
		t.Fatalf("response-start state was lost: %v", err)
	}
	if response.ResponsePayload != "" || response.Elapsed <= 0 {
		t.Fatal("a response body was reported before headers arrived")
	}
}
