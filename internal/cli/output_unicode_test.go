package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewUnicodeOutputDestinations(t *testing.T) {
	for _, variant := range []string{"archive", "bundle archive", "events", "saved result", "saved events", "saved archive"} {
		t.Run(variant, func(t *testing.T) {
			cwd := t.TempDir()
			composed, decomposed := filepath.Join(cwd, "caf\u00e9.json"), filepath.Join(cwd, "cafe\u0301.json")
			if err := os.WriteFile(composed, []byte("sentinel"), 0600); err != nil {
				t.Fatal(err)
			}
			first, err := os.Stat(composed)
			if err != nil {
				t.Fatal(err)
			}
			second, aliasErr := os.Stat(decomposed)
			if aliasErr != nil && !os.IsNotExist(aliasErr) {
				t.Fatal(aliasErr)
			}
			aliases := aliasErr == nil && os.SameFile(first, second)
			t.Logf("Unicode spellings alias: %t", aliases)
			if err := os.Remove(composed); err != nil {
				t.Fatal(err)
			}
			provider, calls := staticLocalProvider(t)
			var args []string
			var artifactStart []byte
			if strings.HasPrefix(variant, "saved ") {
				t.Chdir(cwd)
				plan := savedStaticRegressionPlan(t, cwd, provider)
				raw, err := os.ReadFile(plan)
				if err != nil {
					t.Fatal(err)
				}
				artifactStart = raw
				if err := os.Rename(plan, composed); err != nil {
					t.Fatal(err)
				}
				flag := map[string]string{"saved result": "--output", "saved events": "--events-file", "saved archive": "--archive-output"}[variant]
				args = []string{"run", "--input", composed, "--config", provider, flag, decomposed}
			} else {
				bundleArgs, _ := staticBundleArguments(t, cwd)
				args = bundleArgs
				if variant != "bundle archive" {
					args = append(args[:len(args)-2], "--run-dir", filepath.Join(cwd, "run"))
				}
				flag := "--archive-output"
				if variant == "events" {
					flag = "--events-file"
				}
				args = append(args, "--config", provider, "--output", composed, flag, decomposed)
			}
			code, _, diagnostic := runStaticTestCLI(t, cwd, args...)
			if aliases {
				kind := ""
				body, err := os.ReadFile(composed)
				if err == nil {
					var decoded struct{ Kind string }
					_ = json.Unmarshal(body, &decoded)
					kind = decoded.Kind
				}
				preserved := os.IsNotExist(err)
				if artifactStart != nil {
					preserved = err == nil && bytes.Equal(body, artifactStart)
				}
				if code == 0 || calls.Load() != 0 || !preserved {
					t.Fatalf("unexpected alias handling: exit=%d requests=%d surviving artifact=%q preserved=%t diagnostic=%q readErr=%v", code, calls.Load(), kind, preserved, diagnostic, err)
				}
				return
			}
			if code != 0 || calls.Load() != 1 {
				t.Fatalf("separate destinations rejected: exit=%d requests=%d diagnostic=%q", code, calls.Load(), diagnostic)
			}
			for _, p := range []string{composed, decomposed} {
				if _, err := os.Stat(p); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestBundleUnicodeProtectedPaths(t *testing.T) {
	for _, variant := range []string{"protected manifest", "archive directory"} {
		t.Run(variant, func(t *testing.T) {
			cwd := t.TempDir()
			nfc, nfd := filepath.Join(cwd, "caf\u00e9"), filepath.Join(cwd, "cafe\u0301")
			if err := os.Mkdir(nfc, 0700); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(nfd); os.IsNotExist(err) {
				t.Skip("test volume stores both Unicode spellings separately")
			} else if err != nil {
				t.Fatal(err)
			}
			if err := os.Remove(nfc); err != nil {
				t.Fatal(err)
			}
			provider, calls := staticLocalProvider(t)
			args, dir := staticBundleArguments(t, cwd)
			var code int
			var diag string
			switch variant {
			case "protected manifest":
				args[len(args)-1] = nfc
				output := filepath.Join(nfd, "bundle.json")
				code, _, diag = runStaticTestCLI(t, cwd, append(args, "--config", provider, "--output", output)...)
				body, readErr := os.ReadFile(output)
				var decoded struct{ Kind string }
				_ = json.Unmarshal(body, &decoded)
				if code == 0 || calls.Load() != 0 || !os.IsNotExist(readErr) {
					t.Fatalf("bundle protected manifest aliased: code=%d requests=%d kind=%q diag=%q", code, calls.Load(), decoded.Kind, diag)
				}
			case "archive directory":
				invokeStaticBundle(t, cwd, 0, append(args, "--mode", "static")...)
				code, _, diag = runStaticTestCLI(t, cwd, "archive", "--artifacts-dir", dir, "--output", nfc, "--export-dir", nfd)
				if _, err := os.Stat(nfc); code == 0 || !os.IsNotExist(err) {
					t.Fatalf("archive destination overlap was checked late: code=%d output error=%v diag=%q", code, err, diag)
				}
			}
		})
	}
}
