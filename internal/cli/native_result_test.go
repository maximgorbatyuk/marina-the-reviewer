package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/reviewoutput"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestNativeResultPublication(t *testing.T) {
	cwd := t.TempDir()
	writeStaticTestConfig(t, cwd, "max_line_length = 30\n")
	config, _ := staticLocalProvider(t)
	bundle, _ := staticBundleArguments(t, cwd)
	repo := bundle[2]
	pins := bundle[1 : len(bundle)-2]
	review := append([]string{"review"}, pins...)
	review = append(review, "--config", config)
	snapshot := filepath.Join(cwd, "snapshot.json")
	code, _, diagnostic := runStaticTestCLI(t, cwd, "prepare", "--repo", repo, "--base", "HEAD^", "--output", snapshot)
	if code != 0 {
		t.Fatalf("prepare source: %d: %s", code, diagnostic)
	}
	plan := filepath.Join(cwd, "plan.json")
	code, _, diagnostic = runStaticTestCLI(t, cwd, "plan", "--input", snapshot, "--config", config, "--output", plan)
	if code != 0 {
		t.Fatalf("prepare saved plan: %d: %s", code, diagnostic)
	}
	for _, tc := range []struct {
		name, mode string
		args       []string
	}{
		{"default", "all", review},
		{"static", "static", append(append([]string{}, review...), "--mode", "static")},
		{"ai", "ai", append(append([]string{}, review...), "--mode", "ai")},
		{"all", "all", append(append([]string{}, review...), "--mode", "all")},
		{"run", "ai", []string{"run", "--input", plan, "--config", config}},
		{"bundle", "all", append(bundle, "--config", config)},
		{"bundle-ai", "ai", append(append([]string{}, bundle[:len(bundle)-1]...), filepath.Join(cwd, "bundle-ai"), "--mode", "ai", "--config", config)},
		{"bundle-static", "static", append(append([]string{}, bundle[:len(bundle)-1]...), filepath.Join(cwd, "bundle-static"), "--mode", "static")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{}, tc.args...)
			if !slices.Contains(args, "--artifacts-dir") && tc.mode != "static" {
				args = append(args, "--run-dir", filepath.Join(cwd, tc.name+"-run"))
			}
			code, stdout, diagnostic := runStaticTestCLI(t, cwd, args...)
			if code != 0 {
				t.Fatalf("stdout: %d: %s", code, diagnostic)
			}
			checkNativeResult(t, stdout, tc.mode)
			if tc.args[0] == "review" && !slices.Contains(args, "--artifacts-dir") {
				if i := slices.Index(args, "--run-dir"); i >= 0 {
					args[i+1] += "-file"
				}
			}
			path := filepath.Join(cwd, tc.name+".json")
			code, stdout, diagnostic = runStaticTestCLI(t, cwd, append(args, "--output", path)...)
			if code != 0 || len(stdout) != 0 {
				t.Fatalf("file output: %d, stdout %s: %s", code, stdout, diagnostic)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			checkNativeResult(t, raw, tc.mode)
		})
	}
}

func checkNativeResult(t *testing.T, raw []byte, mode string) {
	t.Helper()
	assertNativeSchema(t, raw)
	var root map[string]json.RawMessage
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	fields := []string{"kind", "mode", "status", "producer", "revision", "static", "ai", "aiReason",
		"staticFindings", "aiFindings", "securityFindings", "securityCoverage"}
	if len(root) != len(fields) || string(root["kind"]) != `"ReviewResult"` || string(root["mode"]) != `"`+mode+`"` {
		t.Fatalf("unexpected result envelope kind=%s mode=%s (%d fields)", root["kind"], root["mode"], len(root))
	}
	for _, field := range fields {
		if _, ok := root[field]; !ok {
			t.Errorf("missing %s", field)
		}
	}
	for _, field := range []string{"staticFindings", "aiFindings", "securityFindings"} {
		var findings []json.RawMessage
		if err := json.Unmarshal(root[field], &findings); err != nil || findings == nil {
			t.Errorf("%s must be an array: %s", field, root[field])
		}
		if field == "staticFindings" && (len(findings) > 0) != (mode != "ai") {
			t.Errorf("expected real static findings only for modes with static analysis: %s", root[field])
		}
	}
	if (string(root["static"]) == "null") != (mode == "ai") ||
		(string(root["ai"]) == "null") != (mode == "static") ||
		string(root["securityFindings"]) != "[]" {
		t.Fatalf("unexpected stage metadata: %s", raw)
	}
}

var nativeSchemaPath = func() string {
	path, err := filepath.Abs("../../schemas/review-result.schema.json")
	if err != nil {
		panic(err)
	}
	return path
}()

func assertNativeSchema(t *testing.T, raw []byte) {
	t.Helper()
	schema := readPublicationFile(t, nativeSchemaPath)
	document, err := jsonschema.UnmarshalJSON(bytes.NewReader(schema))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	const uri = "https://schema.example.invalid/review-result"
	if err := compiler.AddResource(uri, document); err != nil {
		t.Fatal(err)
	}
	compiled, err := compiler.Compile(uri)
	if err != nil {
		t.Fatal(err)
	}
	instance, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := compiled.Validate(instance); err != nil {
		t.Fatal(err)
	}
}

func decodeNativeTest(t *testing.T, raw []byte) reviewoutput.Result {
	t.Helper()
	var result reviewoutput.Result
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&result); err != nil || result.Kind != reviewoutput.Kind {
		t.Fatalf("expected a native review result: %q: %v", result.Kind, err)
	}
	return result
}

func testValue[T any](p *T) T {
	if p == nil {
		var zero T
		return zero
	}
	return *p
}
