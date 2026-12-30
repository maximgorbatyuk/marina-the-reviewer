package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
)

func (r bundleReview) saveRouting(ctx context.Context, input bundleAIInputs) (string, error) {
	bundle, a := r.bundle, r.args
	fingerprint, err := json.Marshal(struct {
		Version        int                         `json:"version"`
		Repository     string                      `json:"repository"`
		BaseSha        string                      `json:"baseSha"`
		StartSha       string                      `json:"startSha"`
		HeadSha        string                      `json:"headSha"`
		PolicySha256   string                      `json:"policySha256"`
		TaskSha256     string                      `json:"taskSha256"`
		Route          any                         `json:"route"`
		ResourcePolicy engine.BundleResourcePolicy `json:"resourcePolicy"`
	}{
		Version: 2, Repository: r.repository, BaseSha: a.baseSHA, StartSha: a.startSHA, HeadSha: a.headSHA,
		PolicySha256: review.Hash(input.prompt), TaskSha256: review.Hash(string(input.task)),
		Route: input.route, ResourcePolicy: r.policyLimits,
	})
	if err != nil {
		return phaseConfiguration, err
	}
	identity := review.Hash(string(fingerprint))
	saved := bundle.Manifest.InvocationSha256
	if r.stage == nil {
		if saved == "" {
			if err = ensureNewBundle(bundle.Directory); err != nil {
				return phaseIdentity, err
			}
		} else if saved != identity {
			return phaseIdentity, errors.New("saved bundle belongs to a different invocation or resource policy")
		}
	} else {
		saved = bundle.Manifest.AIInvocationSHA256
		if saved != "" && saved != identity {
			return phaseIdentity, errors.New("saved AI invocation differs from the selected provider inputs")
		}
	}
	if err = r.commitAIInvocation(ctx, fingerprint, identity); err != nil {
		return phaseIdentity, err
	}
	return "", nil
}

func (r bundleReview) commitAIInvocation(ctx context.Context, fingerprint []byte, identity string) error {
	bundle, a := r.bundle, r.args
	m := &bundle.Manifest
	filename := filepath.Join(bundle.Directory, engine.BundleInvocationFile)
	saved, err := readBundleInvocation(ctx, filename)
	if err != nil {
		return err
	}
	if saved != nil && !bytes.Equal(saved, fingerprint) {
		if r.stage == nil || !bytes.Equal(saved, bundle.StaticInvocationBytes()) {
			return errors.New("saved invocation input changed")
		}
		if err := verifyUnstartedBundleAI(bundle); err != nil {
			return err
		}
	}
	legacyName := filepath.Join(bundle.Directory, engine.LegacyBundleAIInvocationFile)
	legacy, err := readBundleInvocation(ctx, legacyName)
	if err != nil {
		return err
	}
	if legacy != nil && !bytes.Equal(legacy, fingerprint) {
		return errors.New("saved legacy AI invocation input changed")
	}
	if m.InvocationSha256 != identity {
		updated := *m
		updated.InvocationSha256 = identity
		updated.BaseSha, updated.StartSha, updated.HeadSha = a.baseSHA, a.startSHA, a.headSHA
		if r.stage != nil {
			updated.AIInvocationSHA256 = identity
		}
		// A resume can finish publishing the file only with the committed AI fingerprint.
		if err := bundle.SaveInvocationManifestContext(ctx, updated); err != nil {
			return err
		}
	}
	if !bytes.Equal(saved, fingerprint) {
		if err := runstore.AtomicBytesContext(context.WithoutCancel(ctx), filename, fingerprint); err != nil {
			return err
		}
	}
	if legacy != nil {
		return os.Remove(legacyName)
	}
	return nil
}

func saveStaticBundleInvocation(ctx context.Context, bundle *engine.BundleStore) error {
	data := bundle.StaticInvocationBytes()
	filename := filepath.Join(bundle.Directory, engine.BundleInvocationFile)
	saved, err := readBundleInvocation(ctx, filename)
	if err != nil {
		return err
	}
	if saved == nil {
		if err := runstore.AtomicBytesContext(ctx, filename, data); err != nil {
			return err
		}
	} else if !bytes.Equal(saved, data) {
		return errors.New("saved static invocation input changed")
	}
	identity := review.Hash(string(data))
	if bundle.Manifest.InvocationSha256 != identity {
		updated := bundle.Manifest
		updated.InvocationSha256 = identity
		return bundle.SaveInvocationManifestContext(ctx, updated)
	}
	return nil
}

func ensureNewBundle(directory string) error {
	for _, name := range []string{runPlanFile, engine.BundleInvocationFile, engine.LegacyBundleAIInvocationFile, bundleExecutionDir} {
		if _, err := os.Lstat(filepath.Join(directory, name)); !errors.Is(err, os.ErrNotExist) {
			return errors.New("saved bundle artifacts have no committed identity; they must not be rebuilt")
		}
	}
	return nil
}

func verifyUnstartedBundleAI(bundle *engine.BundleStore) error {
	m := bundle.Manifest
	invalid := errors.New("saved provider artifacts have no committed AI invocation")
	if m.Status != statusPrepared || m.FinishedAt != nil || m.PlanHash != "" || m.PlanFileSha256 != "" {
		return invalid
	}
	for _, name := range []string{engine.EntryPlan, engine.EntryResult, engine.EntryDocument, engine.EntryArchive} {
		if _, exists := m.Entries[name]; exists {
			return invalid
		}
	}
	for _, name := range []string{runPlanFile, bundleExecutionDir} {
		if _, err := os.Lstat(filepath.Join(bundle.Directory, name)); !errors.Is(err, os.ErrNotExist) {
			return invalid
		}
	}
	return nil
}

func readBundleInvocation(ctx context.Context, filename string) ([]byte, error) {
	saved, err := runstore.ReadPrivateContext(ctx, filename, runstore.MaximumDocumentBytes)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return saved, err
}
