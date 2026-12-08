package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
)

func TestProgressReportsRequestAndValidation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { okModel(w) }))
	defer server.Close()
	cfg, route := routeFor(t, server.URL, "")
	plan, err := BuildDocument(document(), route, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var stages []string
	_, err = RunObserved(context.Background(), plan, cfg, filepath.Join(t.TempDir(), "run"), func(event Progress) { stages = append(stages, event.Stage) })
	if err != nil {
		t.Fatal(err)
	}
	if len(stages) < 2 || stages[0] != "request" || stages[1] != "validate" {
		t.Fatalf("stages: %v", stages)
	}
}

func TestProgressReportsRetryAndFallback(t *testing.T) {
	for _, mode := range []string{"retry", "fallback"} {
		t.Run(mode, func(t *testing.T) {
			var calls atomic.Int32
			primary := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if calls.Add(1) == 1 || mode == "fallback" {
					w.WriteHeader(503)
					return
				}
				okModel(w)
			}))
			defer primary.Close()
			backup := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { okModel(w) }))
			defer backup.Close()
			url := ""
			if mode == "fallback" {
				url = backup.URL
			}
			cfg, route := routeFor(t, primary.URL, url)
			if mode == "retry" {
				p := cfg.Profiles["primary"]
				p.MaximumAttempts = 2
				cfg.Profiles["primary"] = p
				route.Primary.Profile.MaximumAttempts = 2
			}
			plan, err := BuildDocument(document(), route, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			var stages []string
			_, err = RunObserved(context.Background(), plan, cfg, filepath.Join(t.TempDir(), "run"), func(event Progress) { stages = append(stages, event.Stage) })
			if err != nil || !slices.Contains(stages, mode) {
				t.Fatalf("stages %v: %v", stages, err)
			}
		})
	}
}

func TestProgressCountsIgnoreSupersededWork(t *testing.T) {
	s := state{Works: []work{{Superseded: true}, {Result: &review.BatchResult{}}, {Failure: "failed"}, {}}}
	completed, total := progressCounts(s.Works)
	if completed != 2 || total != 3 {
		t.Fatalf("completed %d total %d", completed, total)
	}
}
