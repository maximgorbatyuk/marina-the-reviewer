package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

const testInputFlag = "--input"

func invokeCompat(t *testing.T, action string, raw []byte, want int, extra ...string) []byte {
	t.Helper()
	var out, diagnostic bytes.Buffer
	args := []string{"compat", action, testInputFlag, "-"}
	if code := Run(append(args, extra...), bytes.NewReader(raw), &out, &diagnostic); code != want {
		t.Fatalf("compat %s exit %d, want %d: %s", action, code, want, diagnostic.String())
	}
	return out.Bytes()
}

const testImportAction = "import"

func TestModelArchiveRoundTripIsNotAValidatedReview(t *testing.T) {
	raw := []byte(`{
        "EvidenceProtocolVersion":3,"RepairAttempt":1,
        "Output":{"checkedBlockIds":[],"findings":[],"strengths":[],"unconfirmedDependencies":[]},
        "Usage":{"InputTokens":10,"OutputTokens":2,"TotalTokens":12},
        "FinishReason":"stop","RejectedStrengthWarnings":["preserved"]
    }`)
	native := invokeCompat(t, testImportAction, raw, 0)
	var artifact marinaArtifact
	if err := json.Unmarshal(native, &artifact); err != nil {
		t.Fatal(err)
	}
	if artifact.Kind != "MarinaArtifact" || artifact.ArtifactType != "ReviewModelOutputArchive" {
		t.Fatalf("wrong kind: %s", native)
	}
	exported := invokeCompat(t, "export", native, 0, "--format", "marina-v3")
	var original, roundTrip any
	if err := json.Unmarshal(raw, &original); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(exported, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(original, roundTrip) {
		t.Fatal("archive metadata changed")
	}
}

func TestUnknownArchiveProtocolIsRejected(t *testing.T) {
	invokeCompat(t, testImportAction, []byte(`{"EvidenceProtocolVersion":99,"Output":{}}`), 5)
}

func TestAuditStrippedResultRemainsAnUnvalidatedArtifact(t *testing.T) {
	raw := json.RawMessage(`{
        "Findings":[],"Strengths":[],"CheckedBlockIds":[],"IsComplete":true,"ValidationPolicyVersion":0
    }`)
	a, ok, e := importArtifact(raw)
	if e != nil || !ok || a.ArtifactType != "SignificantReviewBatchResult" {
		t.Fatalf("valid policy0 DTO rejected: %v", e)
	}
	if a.Kind != "MarinaArtifact" {
		t.Fatal("import claimed fresh validation")
	}
}

func embeddedImportBundle(t *testing.T) ([]byte, review.Graph) {
	t.Helper()
	graph := review.Graph{Sha256: "fixture-graph", Limitations: []string{"from embedded document"}}
	input := review.BatchInput{Version: 3, Purpose: review.ArchitectureReview, Graph: graph,
		Batch: review.Batch{GraphSha256: graph.Sha256}}
	prompt := review.SerializeInput(input)
	input.Graph = review.Graph{Sha256: graph.Sha256}
	raw, err := json.Marshal(map[string]any{
		"Document": review.Document{Graph: graph},
		"Batch": map[string]any{
			"format":             "shared-review-document-v1",
			"documentArtifactId": "embedded-document",
			"batch":              review.PreparedBatch{Input: input, UserPrompt: prompt, InputSha256: review.Hash(prompt)},
		},
		"Plan": json.RawMessage(`{"version":99}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	return raw, graph
}

func TestImportBundlePrefersEmbeddedBatchAndDocument(t *testing.T) {
	raw, graph := embeddedImportBundle(t)
	shared := filepath.Join(t.TempDir(), "shared.json")
	if err := os.WriteFile(shared, []byte(`{"graph":{"sha256":"external-graph"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	out := invokeCompat(t, testImportAction, raw, 0, "--document", shared)
	var imported engine.Document
	if err := json.Unmarshal(out, &imported); err != nil {
		t.Fatal(err)
	}
	got := imported.Document.Graph
	if imported.Kind != "ReviewDocument" || got.Sha256 != graph.Sha256 ||
		len(got.Limitations) != 1 || got.Limitations[0] != graph.Limitations[0] {
		t.Fatalf("import did not restore the graph from the embedded document: %+v", imported)
	}
}
