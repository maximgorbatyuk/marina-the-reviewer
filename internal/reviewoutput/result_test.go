package reviewoutput

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func TestProjectionsKeepCoordinatesAndMissingValues(t *testing.T) {
	local := staticFinding(staticanalysis.Finding{
		Path: "example.go", Base: pointer(0), Delta: pointer(0), Threshold: &staticanalysis.Threshold{},
		Range: staticanalysis.Range{StartLine: 12, StartColumn: 101, EndLine: 12, EndColumn: 112},
		Related: []staticanalysis.RelatedLocation{
			{Path: "first.go", Range: staticanalysis.Range{StartLine: 2}},
			{Path: "second.go"},
		},
	})
	if local.Location.Base != nil || len(local.Location.Related) != 2 ||
		value(local.Location.Head.Range.StartColumn) != 101 || value(local.Location.Head.Range.EndColumn) != 112 ||
		local.Confidence != nil || local.Severity != nil || local.Measurement.Base == nil ||
		value(local.Measurement.Base) != 0 || local.Measurement.Threshold.Value == nil || local.Review != nil {
		t.Fatalf("lost known values or fabricated metadata: %+v", local)
	}
	for _, tc := range []struct {
		oldLine, newLine *int
		severity         int
		want             string
	}{
		{pointer(8), nil, 1, "warning"},
		{nil, pointer(9), 2, "error"},
		{nil, nil, 3, "critical"},
		{nil, nil, 99, ""},
	} {
		a := aiFinding(review.Finding{FilePath: "example.go", OldLine: tc.oldLine, NewLine: tc.newLine, Severity: tc.severity}, nil)
		if (a.Location.Base == nil) != (tc.oldLine == nil) || (a.Location.Head == nil) != (tc.newLine == nil) ||
			value(a.Location.Path) != "example.go" || value(a.Severity) != tc.want ||
			a.Confidence == nil || *a.Confidence != 0 || a.Review.InlineEligible == nil || *a.Review.InlineEligible ||
			a.ID != nil || a.Review.ChunkID != nil || a.Evidence == nil || len(a.Evidence) != 0 {
			t.Fatalf("unexpected AI projection: %+v", a)
		}
		for _, p := range []*Position{a.Location.Base, a.Location.Head} {
			if p != nil && (p.Range.StartLine == nil || p.Range.EndLine != nil ||
				p.Range.StartColumn != nil || p.Range.EndColumn != nil) {
				t.Fatalf("single-line coordinate invented a range: %+v", p)
			}
		}
	}
	unlocated := aiFinding(review.Finding{Message: "Retained without a path"}, nil)
	if unlocated.Location != nil || value(unlocated.Message) == "" {
		t.Fatal("lost a finding without a path")
	}
	redacted := acceptedEvidence(`[{"blockId":"b1","revision":"head","startLine":4,"endLine":6,"quote":"[REDACTED]"}]`,
		map[string]blockPaths{"b1": {head: pointer("sample.go")}})
	if len(redacted) != 1 || redacted[0].Quote != nil || value(redacted[0].Position.Path) != "sample.go" ||
		value(redacted[0].Position.Range.StartLine) != 4 || value(redacted[0].Position.Range.EndLine) != 7 ||
		redacted[0].Position.Range.EndColumn != nil {
		t.Fatalf("redacted evidence lost its coordinates or exposed its quote: %+v", redacted)
	}
}

func TestStaticLiteralProjectionUsesVerifiedRelatedLocations(t *testing.T) {
	span := staticanalysis.Range{StartLine: 3, StartColumn: 2, EndLine: 3, EndColumn: 8}
	finding := staticFinding(staticanalysis.Finding{
		RuleID: staticanalysis.DuplicateStringLiterals, Path: "fixture.java", Range: span, Head: pointer(3),
		Related:               []staticanalysis.RelatedLocation{{Path: "connected.java", Range: span}},
		StringDuplicateAnchor: &staticanalysis.RelatedLocation{Path: "measurement.java", Range: span},
		Publication:           &staticanalysis.Publication{InlineEligible: true},
	})
	if finding.Location == nil || len(finding.Location.Related) != 1 ||
		value(finding.Location.Related[0].Path) != "connected.java" {
		t.Fatalf("measurement companion was projected as related evidence: %+v", finding.Location)
	}
}

func TestSavedStaticFindingSchemaAcceptsLegacyAndRecordedDecisions(t *testing.T) {
	schema, err := jsonschema.NewCompiler().Compile("../../schemas/bundle-static-report.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	report := staticanalysis.Result{
		SchemaVersion: 1, Kind: "StaticReviewResult", Status: staticanalysis.Complete,
		Findings: []staticanalysis.Finding{{
			Source: "static", Path: "fixture.go", RuleID: staticanalysis.MaxLineLength,
			Language: staticanalysis.Go, Severity: staticanalysis.Warning, Message: "Line exceeds the maximum length",
		}},
	}
	for _, tc := range []struct {
		name        string
		publication *staticanalysis.Publication
		valid       bool
	}{
		{name: "legacy", valid: true},
		{name: "eligible", publication: &staticanalysis.Publication{InlineEligible: true}, valid: true},
		{name: "suppressed", publication: &staticanalysis.Publication{SuppressionReason: "low_actionability"}, valid: true},
		{name: "suppressed without reason", publication: &staticanalysis.Publication{}},
		{name: "eligible with reason", publication: &staticanalysis.Publication{InlineEligible: true, SuppressionReason: "low_actionability"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report.Findings[0].Publication = tc.publication
			wire, err := json.Marshal(report)
			if err != nil {
				t.Fatal(err)
			}
			object, err := jsonschema.UnmarshalJSON(bytes.NewReader(wire))
			if err != nil {
				t.Fatal(err)
			}
			if err := schema.Validate(object); (err == nil) != tc.valid {
				t.Fatalf("schema validity: want %t, got %v", tc.valid, err)
			}
		})
	}
}

func TestFindingSchemaSharedByAllSources(t *testing.T) {
	result := New("complete", "review_completed", &engine.StaticStage{Mode: engine.ModeAll,
		Report: staticanalysis.Result{Status: staticanalysis.Complete, Findings: []staticanalysis.Finding{
			{Message: "Retained without a location", Base: pointer(0), Related: []staticanalysis.RelatedLocation{{Path: "related.go"}},
				Publication: &staticanalysis.Publication{SuppressionReason: "unverified_evidence"}},
		}}},
		&engine.Result{Compatibility: engine.Contract(), Status: "complete", Result: review.BatchResult{
			Findings: []review.Finding{{Severity: 3, NewLine: pointer(2), Evidence: `[{"blockId":"b","revision":"head","startLine":2,"endLine":2,"quote":"return value"}]`}},
		}}, nil)
	if result.Revision != nil || result.SecurityCoverage.Status != "skipped" ||
		result.SecurityCoverage.CheckedCount == nil || *result.SecurityCoverage.CheckedCount != 0 ||
		result.SecurityCoverage.SkippedCount != nil || len(result.SecurityFindings) != 0 ||
		len(result.SecurityCoverage.Reasons) != 1 || result.SecurityCoverage.Reasons[0] != "not_configured" {
		t.Fatal("unexpected metadata for a review without a security pass")
	}
	example, err := os.ReadFile("testdata/security-finding.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(example))
	dec.DisallowUnknownFields()
	var security Finding
	if err = dec.Decode(&security); err != nil {
		t.Fatal(err)
	}
	result.SecurityFindings = []Finding{security}
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	schema, err := compiler.Compile("../../schemas/review-result.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	decode := func() map[string]any {
		t.Helper()
		object, err := jsonschema.UnmarshalJSON(bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		root, ok := object.(map[string]any)
		if !ok {
			t.Fatal("review must be an object")
		}
		return root
	}
	if err := schema.Validate(decode()); err != nil {
		t.Fatal(err)
	}
	const findingFields = "source id ruleId language severity confidence title message fingerprint location symbol measurement review evidence security"
	for _, list := range []string{"staticFindings", "aiFindings", "securityFindings"} {
		item := func(root map[string]any) map[string]any {
			return onlyFinding(t, root, list)
		}
		if len(item(decode())) != 15 {
			t.Fatalf("%s did not emit exactly 15 keys", list)
		}
		for _, key := range strings.Fields(findingFields) {
			root := decode()
			delete(item(root), key)
			if schema.Validate(root) == nil {
				t.Errorf("schema accepted missing %s.%s", list, key)
			}
		}
		for key, invalid := range map[string]any{
			"extra": false, "source": "other", "severity": "high", "id": 42, "confidence": 1.1, "evidence": nil,
		} {
			root := decode()
			item(root)[key] = invalid
			if schema.Validate(root) == nil {
				t.Errorf("schema accepted %s.%s=%v", list, key, invalid)
			}
		}
	}
	for key := range decode() {
		root := decode()
		delete(root, key)
		if schema.Validate(root) == nil {
			t.Errorf("schema accepted missing root key %s", key)
		}
	}
	root := decode()
	staticReviewData := func(root map[string]any) map[string]any {
		t.Helper()
		projected := onlyFinding(t, root, "staticFindings")
		data, ok := projected["review"].(map[string]any)
		if !ok {
			t.Fatalf("expected an object for static review, got %+v", projected["review"])
		}
		return data
	}
	reviewData := staticReviewData(root)
	if reviewData["inlineEligible"] != false || reviewData["inlineSuppressionReason"] != "unverified_evidence" ||
		reviewData["purpose"] != nil || reviewData["runId"] != nil || reviewData["passId"] != nil || reviewData["chunkId"] != nil {
		t.Fatalf("static review did not preserve false, the reason and absent IDs: %+v", reviewData)
	}
	for key := range reviewData {
		root := decode()
		data := staticReviewData(root)
		delete(data, key)
		if schema.Validate(root) == nil {
			t.Errorf("schema accepted missing static review field %s", key)
		}
	}
	details, ok := onlyFinding(t, root, "securityFindings")["security"].(map[string]any)
	if !ok {
		t.Fatal("expected a populated security object")
	}
	delete(details, "component")
	if schema.Validate(root) == nil {
		t.Error("schema accepted missing nested security field")
	}
	root = decode()
	onlyFinding(t, root, "aiFindings")["source"] = "static"
	if schema.Validate(root) == nil {
		t.Error("schema accepted a finding in the wrong source array")
	}
	root = decode()
	root["schemaVersion"] = 1
	if schema.Validate(root) == nil {
		t.Error("schema accepted a versioned review document")
	}
}

func onlyFinding(t *testing.T, root map[string]any, list string) map[string]any {
	t.Helper()
	items, ok := root[list].([]any)
	if !ok || len(items) != 1 {
		t.Fatalf("expected one finding in %s", list)
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("expected an object in %s", list)
	}
	return item
}

func TestExportRequiresRepresentableAIData(t *testing.T) {
	if _, err := New("complete", "", nil, nil, nil).ExportAI(); err == nil || !strings.Contains(err.Error(), "no AI result") {
		t.Fatalf("export without AI returned %v", err)
	}
	result := New("complete", "", nil, &engine.Result{
		Compatibility: engine.Contract(), Result: review.BatchResult{Findings: []review.Finding{{
			ID: "id", ReviewRunID: "run", ReviewPassID: "pass", ReviewChunkID: "chunk",
			RuleID: "rule", FilePath: "client.go", Severity: 1, Title: "title", Message: "message", Fingerprint: "fingerprint",
			Evidence: `[{"blockId":"b","revision":"head","startLine":5,"endLine":5,"quote":"[REDACTED]"}]`,
		}}},
	}, nil)
	if _, err := result.ExportAI(); err == nil || !strings.Contains(err.Error(), "evidence is missing") {
		t.Fatalf("export silently dropped a required quote: %v", err)
	}
}
