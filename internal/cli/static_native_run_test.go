package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSavedStaticRunPreservesInput(t *testing.T) {
	for _, output := range []string{"--output", "--events-file"} {
		t.Run(output, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)
			cfg, calls := staticLocalProvider(t)
			planFile := savedStaticRegressionPlan(t, cwd, cfg)
			input, err := os.ReadFile(planFile)
			if err != nil {
				t.Fatal(err)
			}
			code, _, diagnostic := invokeStaticWorkflow(t, "run", "--input", planFile, "--config", cfg, output, planFile)
			after, err := os.ReadFile(planFile)
			var wire struct{ Kind string }
			_ = json.Unmarshal(after, &wire)
			if code != 2 || calls.Load() != 0 || err != nil || !bytes.Equal(input, after) {
				t.Fatalf("exit %d, HTTP %d, saved plan unchanged %t, replacement kind %q, diagnostic %q, read %v", code, calls.Load(), bytes.Equal(input, after), wire.Kind, diagnostic, err)
			}
			code, _, diagnostic = invokeStaticWorkflow(t, "run", "--input", planFile, "--config", cfg)
			if code != 0 || calls.Load() != 1 {
				t.Fatalf("untouched plan exited %d, requests %d, diagnostic %q", code, calls.Load(), diagnostic)
			}
		})
	}
}

func TestSavedStaticRunDeadlineClassification(t *testing.T) {
	for _, tc := range []struct {
		name, wantStatus, wantReason string
		planDeadline, requestTimeout int
		cancelParent, missingKey     bool
		wantCode, wantCalls          int
	}{
		{"plan deadline", "deadline_exceeded", "deadline_exceeded", 1, 10, false, false, 124, 1},
		{"HTTP timeout", "failed", "provider_review_incomplete", 10, 1, false, false, 4, 1},
		{"parent canceled", "canceled", "canceled", 10, 10, true, false, 130, 1},
		{"missing credentials", "failed", "provider_configuration_failed", 1, 10, false, true, 2, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cwd := t.TempDir()
			t.Chdir(cwd)
			writeStaticTestConfig(t, cwd, "severity.max_line_length = \"warning\"\n")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				if tc.cancelParent {
					cancel()
				}
				select {
				case <-r.Context().Done():
				case <-time.After(3 * time.Second):
					w.WriteHeader(http.StatusBadGateway)
				}
			}))
			defer server.Close()
			t.Setenv("STATIC_FINAL_C_KEY", "fake-key")
			cfg := filepath.Join(cwd, "provider.json")
			cfgBytes, err := json.Marshal(map[string]any{
				"version": 1, "routing": map[string]any{"primary": "local"},
				"profiles": map[string]any{"local": map[string]any{
					"baseUrl": server.URL, "model": "fixture", "apiKeyEnv": "STATIC_FINAL_C_KEY",
					"contextLength": 65536, "timeoutSeconds": tc.requestTimeout, "maximumAttempts": 1,
				}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfg, cfgBytes, 0600); err != nil {
				t.Fatal(err)
			}
			path := savedStaticRegressionPlan(t, cwd, cfg)
			var saved map[string]json.RawMessage
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &saved); err != nil {
				t.Fatal(err)
			}
			saved["deadlineSeconds"], err = json.Marshal(tc.planDeadline)
			if err != nil {
				t.Fatal(err)
			}
			raw, err = json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			args := []string{"run", "--input", path, "--config", cfg, "--fail-on", "warning"}
			if tc.missingKey {
				args = append(args, "--api-key-file", filepath.Join(cwd, "missing-key"))
			}
			var out, diagnostics bytes.Buffer
			code := RunContext(ctx, args, strings.NewReader(""), &out, &diagnostics)
			wire := readStaticCombinedTest(t, out.Bytes())
			if code != tc.wantCode || int(calls.Load()) != tc.wantCalls || wire.Status != tc.wantStatus || testValue(wire.AIReason) != tc.wantReason || len(wire.StaticFindings) != 1 {
				t.Fatalf("exit %d, HTTP %d, status %q, reason %q, static findings %d, diagnostic %q", code, calls.Load(), wire.Status, testValue(wire.AIReason), len(wire.StaticFindings), diagnostics.String())
			}
		})
	}
}

func TestNativeRunMissingStateDoesNotResend(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	cfg, calls := staticLocalProvider(t)
	plan := savedStaticRegressionPlan(t, cwd, cfg)
	dir := filepath.Join(cwd, "private")
	args := []string{"run", "--input", plan, "--config", cfg, "--run-dir", dir}
	for range 2 {
		code, _, stderr := invokeStaticWorkflow(t, args...)
		if code != 0 || calls.Load() != 1 {
			t.Fatalf("exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
		}
	}
	code, _, stderr := invokeStaticWorkflow(t, "run", "--input", filepath.Join(dir, "plan.json"), "--config", cfg, "--run-dir", dir)
	if code != 0 || calls.Load() != 1 {
		t.Errorf("resume using private plan: exit %d, requests %d, stderr %q", code, calls.Load(), stderr)
	}
	if err := os.Rename(filepath.Join(dir, "state.json"), filepath.Join(cwd, "old-state.json")); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := invokeStaticWorkflow(t, args...)
	result := readStaticCombinedTest(t, out)
	if code != 5 || calls.Load() != 1 || len(result.StaticFindings) != 1 {
		t.Fatalf("exit %d, requests %d, findings %d, stderr %q", code, calls.Load(), len(result.StaticFindings), stderr)
	}
}
