package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

func TestStaticReportRejectsOversize(t *testing.T) {
	result := staticanalysis.Result{Kind: "StaticReviewResult", Status: staticanalysis.Complete}
	var diagnostics bytes.Buffer
	var accepted bytes.Buffer
	if code := writeStaticReport(t.Context(), result, "-", &accepted, &diagnostics, 4096); code != 0 || diagnostics.Len() != 0 {
		t.Fatalf("writing a report within the limit returned %d: %s", code, &diagnostics)
	}
	if !json.Valid(accepted.Bytes()) || !strings.HasSuffix(accepted.String(), "\n") {
		t.Fatalf("expected one newline-terminated JSON document: %q", &accepted)
	}
	var exact bytes.Buffer
	if code := writeStaticReport(t.Context(), result, "-", &exact, &diagnostics, accepted.Len()); code != 0 || !bytes.Equal(accepted.Bytes(), exact.Bytes()) {
		t.Fatalf("exact-bound output differed: exit %d, output %q, diagnostic %q", code, &exact, &diagnostics)
	}

	for _, destination := range []string{"stdout", "file"} {
		t.Run(destination, func(t *testing.T) {
			var out, errOut bytes.Buffer
			path := "-"
			const previous = "previous report\n"
			if destination == "file" {
				path = filepath.Join(t.TempDir(), "report.json")
				if err := os.WriteFile(path, []byte(previous), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if code := writeStaticReport(t.Context(), result, path, &out, &errOut, accepted.Len()-1); code != 5 || out.Len() != 0 || !strings.Contains(errOut.String(), "size limit") {
				t.Errorf("oversized output: exit %d, stdout %q, diagnostic %q", code, &out, &errOut)
			}
			if destination == "file" {
				data, err := os.ReadFile(path)
				if err != nil || string(data) != previous {
					t.Errorf("oversized output replaced the previous report: %v", err)
				}
			}
		})
	}
}

func TestStaticReportCancellation(t *testing.T) {
	result := staticanalysis.Result{Kind: "StaticReviewResult", Status: staticanalysis.Complete}
	const previous = "previous report\n"
	path := filepath.Join(t.TempDir(), "report.json")
	if err := os.WriteFile(path, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	deadline, stop := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer stop()
	var out, errOut bytes.Buffer
	if code := writeStaticReport(deadline, result, path, &out, &errOut, 4096); code != 124 || out.Len() != 0 || !strings.Contains(errOut.String(), "deadline exceeded") {
		t.Errorf("expired deadline: exit %d, stdout %q, diagnostic %q", code, &out, &errOut)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != previous {
		t.Errorf("deadline replaced the previous report: %v", err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	errOut.Reset()
	if code := writeStaticReport(ctx, result, "-", cancelStaticWriter{cancel}, &errOut, 4096); code != 130 || !strings.Contains(errOut.String(), "review canceled") || strings.Contains(errOut.String(), "output could not be written") {
		t.Errorf("cancellation during output: exit %d, diagnostic %q", code, &errOut)
	}
}

type cancelStaticWriter struct {
	cancel context.CancelFunc
}

func (w cancelStaticWriter) Write([]byte) (int, error) {
	w.cancel()
	return 0, io.ErrClosedPipe
}
