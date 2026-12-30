package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

// ExportPublic exports selected bundle content after removing private execution details.
func (b *BundleStore) ExportPublic(destination string) error {
	destination = filepath.Clean(destination)
	stage, err := b.StaticStageContext(context.Background())
	if err != nil {
		return err
	}
	invocation, err := b.InvocationBytesContext(context.Background())
	if err != nil {
		return err
	}
	parts := map[string]runstore.ContentPart{}
	include := func(refs ...runstore.ContentRef) {
		for _, ref := range refs {
			for _, part := range ref.Parts {
				parts[part.File] = part
			}
		}
	}
	var planBytes []byte
	if stage != nil && !stage.AIAllowed() {
		if _, err = b.StaticArchiveContext(context.Background()); err != nil {
			return err
		}
	} else {
		plan, err := b.LoadPlan()
		if err != nil {
			return err
		}
		archive, err := b.PublicArchive(plan)
		if err != nil {
			return err
		}
		if _, err = b.Snapshot(); err != nil {
			return err
		}
		planBytes, err = b.PlanBytes()
		if err != nil {
			return err
		}
		var stored BundlePlan
		if err := json.Unmarshal(planBytes, &stored); err != nil {
			return err
		}
		include(stored.DocumentRef, archive.ResultRef)
		include(stored.Prepared.Batches...)
		for _, work := range archive.Works {
			include(work.PreparedRef, work.CorrectionRef)
			if work.ResultRef != nil {
				include(*work.ResultRef)
			}
		}
		for _, output := range archive.Outputs {
			include(output.OutputRef)
		}
		for _, raw := range archive.Attempts {
			refs, err := readBundleAttemptReferences(raw)
			if err != nil {
				return err
			}
			include(refs.systemPrompt, refs.userPrompt, refs.requestPayload, refs.responsePayload, refs.rawOutput, refs.schema)
			if refs.diagnostic != nil {
				include(*refs.diagnostic)
			}
		}
	}
	for _, ref := range b.Manifest.Entries {
		reader, err := b.Content.Reader(ref)
		if err != nil {
			return err
		}
		_, err = io.Copy(io.Discard, reader)
		closeErr := reader.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		include(ref)
	}
	target, err := openPublicBundleDestination(destination, b.Content.Limits)
	if err != nil {
		return err
	}
	// Parts from an interrupted invocation can survive without a committed reference.
	for _, path := range slices.Sorted(maps.Keys(parts)) {
		part := parts[path]
		raw, err := runstore.ReadPrivate(filepath.Join(b.Directory, path), runstore.MaximumContentPartBytes)
		if err != nil {
			return err
		}
		if int64(len(raw)) != part.ByteLength || review.Hash(string(raw)) != part.Sha256 {
			return errors.New("public bundle contains a corrupt part")
		}
		if _, err = target.Put(bytes.NewReader(raw)); err != nil {
			return err
		}
	}
	if len(planBytes) != 0 {
		if err = runstore.AtomicBytes(filepath.Join(destination, "plan.json"), planBytes); err != nil {
			return err
		}
	}
	manifest := b.Manifest
	if invocation != nil {
		if err = runstore.AtomicBytes(filepath.Join(destination, BundleInvocationFile), invocation); err != nil {
			return err
		}
		manifest.InvocationSha256 = review.Hash(string(invocation))
	}
	exporter := Identity()
	manifest.Exporter = &exporter
	return runstore.AtomicJSON(filepath.Join(destination, "bundle.json"), manifest)
}

func openPublicBundleDestination(path string, limits runstore.ContentLimits) (*runstore.ContentStore, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(path, 0700); err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil, errors.New("public bundle export requires a new destination directory")
		}
		return nil, err
	}
	return runstore.NewContentStoreWithLimits(path, limits)
}
