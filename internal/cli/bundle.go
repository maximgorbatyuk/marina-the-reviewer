package cli

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"time"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

type bundleOutput struct {
	args        arguments
	out, errOut io.Writer
}

func executeBundle(ctx context.Context, command string, a arguments, streams commandStreams) int {
	output := bundleOutput{args: a, out: streams.out, errOut: streams.errOut}
	fail := func(phase string, err error) int {
		return reportBundleFailure(ctx, nil, phase, err, output)
	}
	if err := ctx.Err(); err != nil {
		return fail(phaseStart, err)
	}
	if err := validateBundleArguments(command, a); err != nil {
		return fail(phaseArguments, err)
	}
	if command == commandArchive {
		return output.archive(ctx, fail)
	}
	policyLimits := engine.BundleResourcePolicy{
		MaximumUniqueBytes: a.maxBundleUniqueBytes, MaximumParts: a.maxBundleParts,
		MaximumPartBytes: runstore.MaximumContentPartBytes, DeadlineSeconds: a.deadlineSeconds,
	}
	bundle, err := engine.OpenBundleWithPolicy(a.artifactsDir, "", policyLimits)
	if err != nil {
		return fail(phaseIdentity, err)
	}
	leaseKey := bundle.Manifest.InvocationSha256
	if leaseKey == "" {
		leaseKey = review.Hash("initial review bundle lease")
	}
	lease, err := runstore.Open(bundle.Directory, leaseKey)
	if err != nil {
		return fail(phaseLease, err)
	}
	defer lease.Close()
	// Mode selection and all state changes must use the manifest observed under the lease.
	bundle, err = engine.OpenBundleWithPolicy(a.artifactsDir, "", policyLimits)
	if err != nil {
		return fail(phaseIdentity, err)
	}
	review := bundleReview{bundleOutput: output, bundle: bundle, policyLimits: policyLimits}
	return review.start(ctx, streams.in)
}

func validateBundleArguments(command string, a arguments) error {
	if command != commandReview && command != commandArchive {
		return errors.New("--artifacts-dir requires review or archive")
	}
	if a.exportDir != "" && command != commandArchive {
		return errors.New(exportDirRequiresBundleArchive)
	}
	if err := validateBundleInputAndOutput(command, a); err != nil {
		return err
	}
	if command == commandArchive {
		return validateArchivePaths(command, a)
	}
	if a.baseSHA == "" || a.startSHA == "" || a.headSHA == "" {
		return errors.New("bundle review requires --base-sha, --start-sha and --head-sha")
	}
	if a.failOn != "" {
		return errors.New("bundle review reports findings independently of its execution status")
	}
	return validateArchivePaths(commandReview, a)
}

func validateBundleInputAndOutput(command string, a arguments) error {
	if a.runDir != "" || a.format != formatNative || a.eventsFile != "" || a.input != "" {
		return errors.New("bundle review fixes its native run directory and requires stored credential references")
	}
	if a.apiKey != "" && (command == commandArchive || a.mode == string(engine.ModeAI)) {
		return errors.New(bundleStoredCredentialsRequired)
	}
	if a.archiveOutput == stdioPath {
		return errors.New("bundle archive requires a private output file")
	}
	return nil
}

type bundleSource struct {
	mode           engine.ReviewMode
	repository     string
	resumingStatic bool
}

type bundleReview struct {
	bundleOutput
	bundleSource
	bundle       *engine.BundleStore
	policyLimits engine.BundleResourcePolicy
	stage        *engine.StaticStage
	phase        bundlePhaseRunner
}

func (r bundleReview) start(ctx context.Context, in io.Reader) int {
	var localBundle *engine.BundleStore
	fail := func(phase string, err error) int {
		return reportBundleFailure(ctx, localBundle, phase, err, r.bundleOutput)
	}
	source, failurePhase, err := r.identify()
	if err != nil {
		return fail(failurePhase, err)
	}
	r.bundleSource = source
	deadline := r.bundle.Manifest.StartedAt.Add(time.Duration(r.bundle.Manifest.DeadlineSeconds) * time.Second)
	if !source.resumingStatic {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
	}
	r.phase = bundlePhase(ctx, r.errOut)
	if source.mode == engine.ModeAI {
		return r.runAI(ctx, in, fail)
	}
	stage, committed, failurePhase, err := r.prepareStatic(ctx)
	if committed {
		localBundle = r.bundle
	}
	if err != nil {
		return fail(failurePhase, err)
	}
	if source.resumingStatic && r.bundle.Manifest.FinishedAt == nil {
		// Verify the saved report even when the deadline has already ended work.
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadline(ctx, deadline)
		defer cancel()
		r.phase = bundlePhase(ctx, r.errOut)
	}
	r.stage = stage
	return r.afterStatic(ctx, in, fail)
}

func (r bundleReview) afterStatic(ctx context.Context, in io.Reader, fail bundleFailure) int {
	if !r.stage.AIAllowed() {
		archive, err := r.bundle.FinishStaticContext(ctx)
		if err != nil {
			return fail(phaseArchive, err)
		}
		return r.finishStatic(ctx, r.bundle, archive, r.stage)
	}
	if err := ctx.Err(); err != nil {
		return fail(phaseStaticResume, err)
	}
	if failurePhase, err := verifyBundleAIFence(r.bundle); err != nil {
		return fail(failurePhase, err)
	}
	return r.runAI(ctx, in, fail)
}

func verifyBundleAIFence(bundle *engine.BundleStore) (string, error) {
	if bundle.Manifest.AIInvocationSHA256 == "" {
		if err := verifyUnstartedBundleAI(bundle); err != nil {
			return phaseIdentity, err
		}
	}
	if bundle.Manifest.FinishedAt != nil &&
		(bundle.Manifest.Entries[engine.EntryPlan].Sha256 == "" ||
			bundle.Manifest.Entries[engine.EntryResult].Sha256 == "") {
		return phaseRecovery, errors.New("completed bundle has no committed plan or result")
	}
	return "", nil
}

type bundlePhaseRunner func(string, func() error) error
type bundleFailure func(string, error) int

func (r bundleReview) identify() (bundleSource, string, error) {
	a, m := r.args, r.bundle.Manifest
	sameSource := m.BaseSha == a.baseSHA && m.StartSha == a.startSHA && m.HeadSha == a.headSHA
	if m.ResourcePolicy != r.policyLimits || m.BaseSha != "" && !sameSource {
		err := errors.New("saved source or resource policy does not match the pinned invocation")
		return bundleSource{}, phaseIdentity, err
	}
	mode, err := bundleReviewMode(a.mode, m)
	if err != nil {
		return bundleSource{}, phaseIdentity, err
	}
	stop := staticanalysis.Severity(a.stopBeforeAI)
	if stop != "" && (mode != engine.ModeAll || !isFindingThreshold(stop)) {
		err := errors.New("--stop-before-ai-on requires mode all and a warning, error or critical threshold")
		return bundleSource{}, phaseArguments, err
	}
	resumingStatic := mode != engine.ModeAI && m.InvocationSha256 != ""
	repository, err := filepath.Abs(a.repo)
	if err == nil {
		if resumingStatic {
			repository, err = physicalArchivePath(repository)
		} else {
			repository, err = filepath.EvalSymlinks(repository)
		}
	}
	if err != nil {
		return bundleSource{}, phaseConfiguration, err
	}
	return bundleSource{mode: mode, repository: repository, resumingStatic: resumingStatic}, "", nil
}

func bundleReviewMode(requested string, manifest engine.ArtifactBundle) (engine.ReviewMode, error) {
	_, hasStatic := manifest.Entries[engine.EntryStatic]
	hasStaticMetadata := hasStatic || manifest.StaticDigest != "" ||
		manifest.RepositorySHA256 != "" || manifest.AIInvocationSHA256 != ""
	if manifest.Mode == "" && hasStaticMetadata {
		return "", errors.New("saved static bundle mode is missing")
	}
	mode := engine.ReviewMode(requested)
	if mode == "" {
		if manifest.Mode != "" {
			mode = manifest.Mode
		} else if manifest.InvocationSha256 != "" {
			mode = engine.ModeAI
		} else {
			mode = engine.ModeAll
		}
	}
	if mode != engine.ModeAI && mode != engine.ModeStatic && mode != engine.ModeAll {
		return "", errors.New("bundle mode must be ai, all or static")
	}
	if manifest.InvocationSha256 != "" {
		stored := manifest.Mode
		if stored == "" {
			stored = engine.ModeAI
		}
		if mode != stored {
			return "", errors.New("saved bundle belongs to a different review mode")
		}
	}
	return mode, nil
}

func validateBundleOutput(directory, path string) error {
	if path == "" {
		return nil
	}
	resolved, err := protectedArchivePath(path)
	if err != nil || resolved == "" {
		return err
	}
	// Bundle storage makes the root absolute and cleans it before filesystem access.
	directory, err = filepath.Abs(directory)
	if err != nil {
		return err
	}
	directory, err = physicalArchivePath(directory)
	if err != nil {
		return err
	}
	if withinDirectory(resolved, directory, bundleProtectedPathAlias) {
		return errors.New(bundleOutputProtected)
	}
	for _, name := range []string{
		bundleManifestFile, runPlanFile, engine.BundleInvocationFile, engine.LegacyBundleAIInvocationFile,
		writerLockFile, runStateFile, bundleContentDir, bundleExecutionDir,
	} {
		protected := filepath.Join(directory, name)
		isDirectory := name == bundleContentDir || name == bundleExecutionDir
		if bundleProtectedPathAlias(resolved, protected) ||
			isDirectory && withinDirectory(protected, resolved, bundleProtectedPathAlias) {
			return errors.New(bundleOutputProtected)
		}
	}
	return nil
}

func bundleProtectedPathAlias(left, right string) bool {
	return strings.EqualFold(left, right) || archivePathsAlias(left, right)
}

func withinDirectory(directory, path string, aliases func(string, string) bool) bool {
	for {
		if aliases(directory, path) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}
