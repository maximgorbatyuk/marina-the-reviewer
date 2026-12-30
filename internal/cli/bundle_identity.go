package cli

import (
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
	inputName := bundleInvocationFile
	if r.stage == nil {
		if err = saveBundleInvocationIdentity(ctx, bundle, identity, a); err != nil {
			return phaseIdentity, err
		}
	} else {
		inputName = bundleAIInvocationFile
		saved := bundle.Manifest.AIInvocationSHA256
		if saved != "" && saved != identity {
			return phaseIdentity, errors.New("saved AI invocation differs from the selected provider inputs")
		}
	}
	if err = commitBundleInvocation(ctx, filepath.Join(bundle.Directory, inputName), fingerprint); err != nil {
		return phaseIdentity, err
	}
	if r.stage != nil && bundle.Manifest.AIInvocationSHA256 == "" {
		bundle.Manifest.AIInvocationSHA256 = identity
		if err = bundle.SaveManifestContext(ctx); err != nil {
			return phaseIdentity, err
		}
	}
	return "", nil
}

func saveBundleInvocationIdentity(ctx context.Context, bundle *engine.BundleStore, identity string, a arguments) error {
	if saved := bundle.Manifest.InvocationSha256; saved != "" {
		if saved != identity {
			return errors.New("saved bundle belongs to a different invocation or resource policy")
		}
		return nil
	}
	if err := ensureNewBundle(bundle.Directory); err != nil {
		return err
	}
	bundle.Manifest.InvocationSha256 = identity
	bundle.Manifest.BaseSha, bundle.Manifest.StartSha, bundle.Manifest.HeadSha = a.baseSHA, a.startSHA, a.headSHA
	return bundle.SaveManifestContext(ctx)
}

func ensureNewBundle(directory string) error {
	for _, name := range []string{runPlanFile, bundleInvocationFile, bundleAIInvocationFile, bundleExecutionDir} {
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

func commitBundleInvocation(ctx context.Context, filename string, data []byte) error {
	saved, err := runstore.ReadPrivateContext(ctx, filename, runstore.MaximumDocumentBytes)
	if errors.Is(err, os.ErrNotExist) {
		return runstore.AtomicBytesContext(ctx, filename, data)
	}
	if err != nil {
		return err
	}
	if string(saved) != string(data) {
		return errors.New("saved invocation input changed")
	}
	return nil
}
