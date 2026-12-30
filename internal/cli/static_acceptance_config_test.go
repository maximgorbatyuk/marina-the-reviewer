package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/reviewoutput"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func TestStaticAcceptanceConfigIsolation(t *testing.T) {
	repo := staticAcceptanceConfigRepository(t)
	configured, independent := t.TempDir(), t.TempDir()
	nested := filepath.Join(repo, "nested")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	policyPath := writeStaticTestConfig(t, configured, `max_file_lines = 400
max_methods_per_type = 16
max_function_lines = 50
duplicate_code_blocks = 12

[languages.go]
max_function_lines = 65
`)
	provider, calls := staticLocalProvider(t)
	review := []string{"review", "--repo", repo, "--base", "HEAD^", "--config", provider, "--no-fallback"}
	type report struct {
		*reviewoutput.StaticMetadata
		Findings []reviewoutput.Finding
		Revision *reviewoutput.Revision
	}
	staticReport := func(result reviewoutput.Result) report {
		return report{result.Static, result.StaticFindings, result.Revision}
	}
	var modelInputs []string
	runReview := func(cwd string, args []string) report {
		t.Helper()
		code, out, stderr := runStaticTestCLI(t, cwd, args...)
		result := readStaticCombinedTest(t, out)
		if code != 0 || result.AI == nil || result.Static.Status != staticanalysis.Complete || result.Static.CheckedFiles != 3 {
			t.Fatalf("combined review from %s: exit %d, report %s, checked %d, AI %t, stderr %q",
				cwd, code, result.Static.Status, result.Static.CheckedFiles, result.AI != nil, stderr)
		}
		var inputs []string
		for _, attempt := range result.AI.Attempts {
			inputs = append(inputs, attempt.InputSha256)
		}
		slices.Sort(inputs)
		if len(inputs) == 0 || inputs[0] == "" {
			t.Fatal("combined review has no measured AI input")
		}
		if modelInputs == nil {
			modelInputs = inputs
		} else if !slices.Equal(inputs, modelInputs) {
			t.Fatal("the same pinned diff produced different AI inputs after a static policy change")
		}
		return staticReport(result)
	}
	freshReview := func(cwd string) report {
		t.Helper()
		before := calls.Load()
		report := runReview(cwd, review)
		if calls.Load() == before {
			t.Fatal("fresh review did not execute AI")
		}
		return report
	}
	defaults := freshReview(independent)
	expectedDefaults := staticanalysis.DefaultPolicy()
	if defaults.Policy == nil || staticanalysis.Policy(*defaults.Policy).Hash() != expectedDefaults.Hash() || len(defaults.Findings) != 1 ||
		testValue(defaults.Findings[0].RuleID) != string(staticanalysis.DuplicateCodeBlocks) || testValue(defaults.Findings[0].Location.Path) != "copy.go" ||
		defaults.Findings[0].Measurement.Threshold == nil || testValue(defaults.Findings[0].Measurement.Threshold.Kind) != string(staticanalysis.LowerBound) || testValue(defaults.Findings[0].Measurement.Threshold.Value) != 10 {
		t.Fatalf("default policy and duplicate finding differ: %+v", defaults.Findings)
	}
	if nestedReport := freshReview(nested); !reflect.DeepEqual(nestedReport, defaults) {
		t.Fatal("the nested CWD inherited its repository's config")
	}
	disk := freshReview(repo)
	if disk.Policy == nil || staticanalysis.Policy(*disk.Policy).Rule(staticanalysis.Go, staticanalysis.MaxFileLines).Threshold != 900 ||
		len(disk.Findings) != 0 {
		t.Fatalf("the repository CWD should use its on-disk values: %+v", disk.Findings)
	}

	custom := freshReview(configured)
	type expectedMetric struct {
		path      string
		base      int
		head      int
		threshold staticanalysis.Threshold
	}
	want := map[staticanalysis.RuleID]expectedMetric{
		staticanalysis.MaxFileLines:        {"boundary.go", 400, 401, staticanalysis.Threshold{Kind: staticanalysis.UpperBound, Value: 400}},
		staticanalysis.MaxMethodsPerType:   {"Example.java", 16, 17, staticanalysis.Threshold{Kind: staticanalysis.UpperBound, Value: 16}},
		staticanalysis.MaxFunctionLines:    {"Example.java", 0, 55, staticanalysis.Threshold{Kind: staticanalysis.UpperBound, Value: 50}},
		staticanalysis.DuplicateCodeBlocks: {"copy.go", 0, 12, staticanalysis.Threshold{Kind: staticanalysis.LowerBound, Value: 12}},
	}
	if custom.Policy == nil || staticanalysis.Policy(*custom.Policy).Rule(staticanalysis.Go, staticanalysis.MaxFunctionLines).Threshold != 65 ||
		staticanalysis.Policy(*custom.Policy).Rule(staticanalysis.Java, staticanalysis.MaxFunctionLines).Threshold != 50 || len(custom.Findings) != len(want) {
		t.Fatalf("unexpected configured metrics: %+v", custom.Findings)
	}
	for _, finding := range custom.Findings {
		rule := staticanalysis.RuleID(testValue(finding.RuleID))
		expected, ok := want[rule]
		if !ok || expected.path != testValue(finding.Location.Path) || finding.Measurement == nil || finding.Measurement.Head == nil || *finding.Measurement.Head != expected.head ||
			finding.Measurement.Threshold == nil || testValue(finding.Measurement.Threshold.Kind) != string(expected.threshold.Kind) || testValue(finding.Measurement.Threshold.Value) != expected.threshold.Value {
			t.Fatalf("unexpected configured finding: %+v", finding)
		}
		if expected.base > 0 && (finding.Measurement.Base == nil || *finding.Measurement.Base != expected.base) {
			t.Fatalf("unexpected previous measurement for %s: %+v", rule, finding.Measurement.Base)
		}
		delete(want, rule)
	}

	artifacts := t.TempDir()
	snapshotPath, planPath := filepath.Join(artifacts, "snapshot.json"), filepath.Join(artifacts, "plan.json")
	beforePlan := calls.Load()
	if code, _, stderr := runStaticTestCLI(t, configured, "prepare", "--repo", repo, "--base", "HEAD^", "--output", snapshotPath); code != 0 {
		t.Fatalf("prepare: exit %d, stderr %q", code, stderr)
	}
	if code, _, stderr := runStaticTestCLI(t, configured, "plan", "--mode", "all", "--config", provider, "--input", snapshotPath, "--output", planPath); code != 0 || calls.Load() != beforePlan {
		t.Fatalf("plan: exit %d, requests %d, stderr %q", code, calls.Load()-beforePlan, stderr)
	}
	data, err := os.ReadFile(planPath)
	if err != nil {
		t.Fatal(err)
	}
	var plan engine.Plan
	if err := json.Unmarshal(data, &plan); err != nil || plan.Static == nil || !reflect.DeepEqual(staticReport(reviewoutput.New("", "", plan.Static, nil, &plan)), custom) {
		t.Fatalf("plan should retain the report produced with the configured policy: decode %v", err)
	}

	if err := os.WriteFile(policyPath, []byte(`max_file_lines = 401
max_methods_per_type = 17
max_function_lines = 55
duplicate_code_blocks = 13
`), 0600); err != nil {
		t.Fatal(err)
	}
	updated := freshReview(configured)
	if len(updated.Findings) != 0 || testValue(updated.PolicySha256) == testValue(custom.PolicySha256) ||
		!reflect.DeepEqual(updated.Revision, custom.Revision) {
		t.Fatalf("fresh review with equal maxima and a higher minimum: %+v", updated.Findings)
	}

	args := []string{"run", "--input", planPath, "--config", provider, "--run-dir", filepath.Join(artifacts, "run")}
	beforeRun := calls.Load()
	if resumed := runReview(configured, args); calls.Load() == beforeRun || !reflect.DeepEqual(resumed, custom) {
		t.Fatal("starting the saved plan did not use its previously fixed policy")
	}
	afterRun := calls.Load()
	if resumed := runReview(nested, args); calls.Load() != afterRun || !reflect.DeepEqual(resumed, custom) {
		t.Fatal("resuming the saved plan changed its static stage or repeated model requests")
	}
}

func staticAcceptanceConfigRepository(t *testing.T) string {
	t.Helper()
	var goBase, goHead, javaHelpers, javaMethod, block strings.Builder
	goBase.WriteString("package sample\n")
	goHead.WriteString("package sample\n")
	for i := range 399 {
		name := fmt.Sprintf("const retained%d = %d\n", i, i)
		goBase.WriteString(name)
		if i < 345 {
			goHead.WriteString(name)
		}
	}
	goHead.WriteString("func evaluate(value int) int {\n")
	javaMethod.WriteString("    int evaluate(int value) {\n")
	for i := 1; i <= 52; i++ {
		fmt.Fprintf(&goHead, "    value += %d\n", i)
		fmt.Fprintf(&javaMethod, "        value += %d;\n", i)
	}
	goHead.WriteString("    return value\n}\n")
	javaMethod.WriteString("        return value;\n    }\n")
	for i := range 16 {
		fmt.Fprintf(&javaHelpers, "    int helper%d() { return %d; }\n", i, i)
	}
	for i := 101; i <= 112; i++ {
		fmt.Fprintf(&block, "    value += %d\n", i)
	}
	const javaClass = "class Example {\n"
	repo := staticTestRepositoryPair(t,
		map[string]string{
			"boundary.go":  goBase.String(),
			"Example.java": javaClass + javaHelpers.String() + "}\n",
			"original.go":  "package sample\nfunc original(value int) int {\n" + block.String() + "    return value\n}\n",
		},
		map[string]string{
			"boundary.go":  goHead.String(),
			"Example.java": javaClass + javaHelpers.String() + javaMethod.String() + "}\n",
			"copy.go":      "package sample\nfunc copied(value int) int {\n" + block.String() + "    return value*2\n}\n",
		})
	pinned := writeStaticTestConfig(t, repo, "max_file_lines = 1\nmax_methods_per_type = 0\nmax_function_lines = 1\nduplicate_code_blocks = 99\n")
	for _, args := range [][]string{{"add", "--", ".marinadoreview/config.toml"}, {"commit", "--amend", "--no-edit", "--no-gpg-sign"}} {
		options := []string{"-c", "core.hooksPath=/dev/null", "-c", "core.autocrlf=false", "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid"}
		cmd := exec.CommandContext(t.Context(), "git", append(options, args...)...)
		cmd.Dir = repo
		for _, value := range os.Environ() {
			if !strings.HasPrefix(value, "GIT_") {
				cmd.Env = append(cmd.Env, value)
			}
		}
		cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("pin config in fixture: git %v: %v\n%s", args, err, out)
		}
	}
	if err := os.WriteFile(pinned, []byte("max_file_lines = 900\nmax_methods_per_type = 40\nmax_function_lines = 80\nduplicate_code_blocks = 13\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return repo
}
