package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/reviewoutput"
)

func TestStaticPublicationReviewContract(t *testing.T) {
	repo := staticTestRepository(t, map[string]string{"sample.go": "package fixture\n\nfunc run() int {\n\tx := 1; x = x; y := 0; y = y; _ = \"a deliberately long string used in a temporary test\"; return x + y\n}\n"})
	cwd := t.TempDir()
	writeStaticTestConfig(t, cwd, "max_line_length = 80\nseverity.max_line_length = 'error'\n")
	args := []string{"review", "--mode", "static", "--repo", repo, "--base", "HEAD^", "--fail-on", "error"}
	code, out, diagnostics := runStaticTestCLI(t, cwd, args...)
	if code != 10 {
		t.Fatalf("static exit %d: %s", code, diagnostics)
	}
	result := decodeStaticTestResult(t, out)
	if result.Status != "complete" || result.Static == nil || len(result.StaticFindings) != 3 {
		t.Fatalf("expected a metric and two independent assignments: %s", out)
	}
	var raw struct{ StaticFindings []map[string]json.RawMessage }
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatal(err)
	}
	for i, finding := range result.StaticFindings {
		wire := raw.StaticFindings[i]
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(wire["review"], &fields); err != nil || len(fields) != 6 {
			t.Errorf("expected all static finding review keys, got %s (%v)", wire["review"], err)
			continue
		}
		for _, key := range []string{"runId", "passId", "chunkId", "purpose"} {
			if string(fields[key]) != "null" {
				t.Errorf("%s must be explicit null, got %s", key, fields[key])
			}
		}
		if string(wire["id"]) != "null" || string(wire["evidence"]) != "[]" ||
			finding.Location == nil || finding.Location.Head == nil || testValue(finding.Location.Head.Range.StartLine) != 4 ||
			finding.Location.Related == nil || len(finding.Location.Related) != 0 {
			t.Fatalf("missing nulls, arrays or the real changed anchor: %s", wire)
		}
		switch testValue(finding.RuleID) {
		case "MAX_LINE_LENGTH":
			if string(fields["inlineEligible"]) != "false" || string(fields["inlineSuppressionReason"]) != `"low_actionability"` ||
				finding.Measurement == nil || finding.Measurement.Base != nil || testValue(finding.Measurement.Head) <= 80 {
				t.Errorf("expected a suppressed diagnostic with a preserved measurement: %s", wire)
			}
		case "SELF_ASSIGNMENT":
			if string(fields["inlineEligible"]) != "true" || string(fields["inlineSuppressionReason"]) != "null" {
				t.Errorf("expected an eligible independent recommendation: %s", wire)
			}
		default:
			t.Fatalf("unexpected finding: %s", wire)
		}
	}
	if discussions, summary := staticConsumerPublication(result.StaticFindings, "sample.go", 4, true); discussions != 2 || summary != 0 {
		t.Errorf("native consumer: got %d discussions and %d summary findings, want 2 and 0", discussions, summary)
	}
	if discussions, summary := staticConsumerPublication(result.StaticFindings[:1], "sample.go", 4, true); discussions != 1 || summary != 0 {
		t.Errorf("native consumer: got %d discussions and %d summary findings, want 1 and 0", discussions, summary)
	}
	if discussions, summary := staticConsumerPublication(result.StaticFindings, "sample.go", 5, true); discussions != 0 || summary != 0 {
		t.Errorf("native consumer: got %d discussions and %d summary findings for an unmapped line, want 0 and 0", discussions, summary)
	}
	if _, summary := staticConsumerPublication(result.StaticFindings, "sample.go", 4, false); summary != 3 {
		t.Errorf("a summary that includes architecture findings should render all three projected findings, got %d", summary)
	}
	destination := filepath.Join(cwd, "review.json")
	code, stdout, diagnostics := runStaticTestCLI(t, cwd, append(args, "--output", destination)...)
	if code != 10 || len(stdout) != 0 || !reflect.DeepEqual(result.StaticFindings, decodeStaticTestResult(t, readPublicationFile(t, destination)).StaticFindings) {
		t.Fatalf("file review differed from stdout, exit %d: %s", code, diagnostics)
	}
}

func TestStaticPublicationConsumerKeepsOneRecommendationWithRelatedEvidence(t *testing.T) {
	const before = "package fixture\nfunc pick(a, b, c bool) int {\n if a { return 1\n } else if b { return 2\n } else if c { return 3\n }; return 4\n}\n"
	const after = "package fixture\nfunc pick(a, b, c bool) int {\n if a { return 1\n } else if b { return 2\n } else if b { return 3\n }; return 4\n}\n"
	repo := staticTestRepositoryPair(t, map[string]string{"sample.go": before}, map[string]string{"sample.go": after})
	code, out, diagnostics := runStaticTestCLI(t, t.TempDir(), "review", "--mode", "static", "--repo", repo, "--base", "HEAD^")
	if code != 0 {
		t.Fatalf("static exit %d: %s", code, diagnostics)
	}
	findings := decodeStaticTestResult(t, out).StaticFindings
	if len(findings) != 1 || testValue(findings[0].RuleID) != "DUPLICATE_CONDITIONS" ||
		findings[0].Location == nil || len(findings[0].Location.Related) != 1 ||
		testValue(findings[0].Location.Related[0].Range.StartLine) != 4 {
		t.Fatalf("expected one recommendation with one proven related expression: %s", out)
	}
	if discussions, summary := staticConsumerPublication(findings, "sample.go", 5, true); discussions != 1 || summary != 0 {
		t.Errorf("native consumer: got %d discussions and %d summary findings, want 1 and 0", discussions, summary)
	}
}

func TestStaticPublicationBundleResumeUsesSavedDecision(t *testing.T) {
	cwd := t.TempDir()
	policy := writeStaticTestConfig(t, cwd, "max_line_length = 30\nseverity.max_line_length = 'error'\n")
	args, dir := staticBundleArguments(t, cwd)
	output := filepath.Join(cwd, "result.json")
	args = append(args, "--mode", "static", "--output", output)
	firstManifest := invokeStaticBundle(t, cwd, 0, args...)
	first := decodeStaticTestResult(t, readPublicationFile(t, output))
	if len(first.StaticFindings) != 1 || first.StaticFindings[0].Review == nil ||
		first.StaticFindings[0].Review.InlineEligible == nil || *first.StaticFindings[0].Review.InlineEligible {
		t.Fatalf("bundle did not save the suppressed static outcome: %+v", first.StaticFindings)
	}
	anchor := first.StaticFindings[0].Location.Head
	if discussions, summary := staticConsumerPublication(first.StaticFindings, *anchor.Path, *anchor.Range.StartLine, true); discussions != 0 || summary != 0 {
		t.Errorf("native consumer: got %d discussions and %d summary findings for a suppressed diagnostic, want 0 and 0", discussions, summary)
	}
	if err := os.WriteFile(policy, []byte("max_line_length = 1000\n"), 0600); err != nil {
		t.Fatal(err)
	}
	resumedManifest := invokeStaticBundle(t, cwd, 0, args...)
	resumed := decodeStaticTestResult(t, readPublicationFile(t, output))
	if firstManifest.Entries["static"].Sha256 != resumedManifest.Entries["static"].Sha256 ||
		!reflect.DeepEqual(first.StaticFindings, resumed.StaticFindings) {
		t.Fatalf("resume changed the static stage or publication decision: %+v", resumed.StaticFindings)
	}
	bundle, err := engine.OpenBundle(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	delete(bundle.Manifest.Entries, "archive")
	bundle.Manifest.FinishedAt, bundle.Manifest.Status = nil, "prepared"
	if err := bundle.SaveManifest(); err != nil {
		t.Fatal(err)
	}
	invokeStaticBundle(t, cwd, 0, "archive", "--artifacts-dir", dir)
	invokeStaticBundle(t, cwd, 0, args...)
	recovered := decodeStaticTestResult(t, readPublicationFile(t, output))
	if !reflect.DeepEqual(first.StaticFindings, recovered.StaticFindings) {
		t.Fatalf("archive recovery changed publication decisions: %+v", recovered.StaticFindings)
	}
}

// staticConsumerPublication mirrors the publication gates for projected architecture findings at a Head diff anchor.
func staticConsumerPublication(findings []reviewoutput.Finding, path string, line int, nativeInlineOnly bool) (discussions, summary int) {
	for _, finding := range findings {
		if !nativeInlineOnly {
			summary++
		}
		if finding.Location == nil {
			continue
		}
		position := finding.Location.Head
		if position == nil || testValue(position.Path) != path ||
			position.Revision != nil && *position.Revision != "head" ||
			position.Range == nil || testValue(position.Range.StartLine) != line {
			continue
		}
		if review := finding.Review; review != nil &&
			(review.InlineEligible != nil && !*review.InlineEligible || testValue(review.InlineSuppressionReason) != "") {
			continue
		}
		discussions++
	}
	return discussions, summary
}
