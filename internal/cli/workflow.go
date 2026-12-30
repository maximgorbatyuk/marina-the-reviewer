package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/review"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

type commandStreams struct {
	in          io.Reader
	out, errOut io.Writer
}

func execute(ctx context.Context, args []string, in io.Reader, out, errOut io.Writer) int {
	streams := commandStreams{in: in, out: out, errOut: errOut}
	command, rest := args[0], args[1:]
	switch command {
	case "capabilities":
		return showCapabilities(out, errOut)
	case "prompts":
		return showPrompt(rest, out, errOut)
	}
	command, rest, err := nativeCommand(command, rest)
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return 2
	}
	a, err := parseArguments(command, rest, errOut)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return 2
	}
	if err := validateProviderOptions(command, a); err != nil {
		return reportArgumentError(ctx, a, err, out, errOut)
	}
	mode, err := reviewMode(command, a)
	if err != nil {
		return reportArgumentError(ctx, a, err, out, errOut)
	}
	if a.exportDir != "" {
		a.exportDir, err = physicalArchivePath(a.exportDir)
		if err != nil {
			return reportArgumentError(ctx, a, errors.New("could not resolve the bundle export destination"), out, errOut)
		}
	}
	if err := validateReviewOutputPaths(command, a); err != nil {
		return reportArgumentError(ctx, a, err, out, errOut)
	}
	if a.artifactsDir != "" {
		return executeBundle(ctx, command, a, streams)
	}
	return executeNative(ctx, command, a, mode, streams)
}

func reportArgumentError(ctx context.Context, a arguments, err error, out, errOut io.Writer) int {
	if a.artifactsDir != "" {
		return reportBundleFailure(ctx, nil, phaseArguments, err, bundleOutput{args: a, out: out, errOut: errOut})
	}
	_, _ = fmt.Fprintln(errOut, err)
	return 2
}

func supportsProviderOptions(command string) bool {
	return command == commandPlan || command == commandReview
}

func validateProviderOptions(command string, a arguments) error {
	if a.requestTimeoutSeconds != 0 && (!supportsProviderOptions(command) ||
		a.requestTimeoutSeconds < 1 || a.requestTimeoutSeconds > 86400) {
		return errors.New("--request-timeout-seconds requires plan or review and a value from 1 to 86400")
	}
	if a.provider != "" && !supportsProviderOptions(command) {
		return errors.New("--provider requires plan or review")
	}
	return nil
}

func nativeCommand(command string, rest []string) (string, []string, error) {
	if command == commandConfig {
		if len(rest) == 0 || rest[0] != configInitAction {
			return "", nil, errors.New("usage: marinadoreview config init [--config PATH]")
		}
		command = commandConfigInit
		rest = rest[1:]
	}
	if command == "compat" {
		if len(rest) > 0 {
			name := "compat-" + rest[0]
			if name == commandCompatImport || name == commandCompatExport {
				return name, rest[1:], nil
			}
		}
		return "", nil, errors.New("usage: marinadoreview compat import|export --input PATH")
	}
	switch command {
	case commandPrepare, commandPlan, commandRun, commandReview, commandValidate, commandArchive,
		commandCompatImport, commandCompatExport, commandConfigInit:
	default:
		return "", nil, fmt.Errorf("unknown command: %s", command)
	}
	return command, rest, nil
}

func showCapabilities(out, errOut io.Writer) int {
	languages := staticanalysis.SupportedLanguages()
	byLanguage := make(map[staticanalysis.Language][]staticanalysis.RuleID, len(languages))
	for _, language := range languages {
		byLanguage[language] = staticanalysis.RulesForLanguage(language)
	}
	return outputValue(map[string]any{
		"tool":                          "marina-the-reviewer",
		"command":                       "marinadoreview",
		jsonSchemaVersion:               1,
		"protocolVersion":               3,
		"validationPolicyVersion":       2,
		"baselineCommit":                engine.Baseline,
		"executionArchiveVersion":       engine.ExecutionArchiveVersion,
		"reviewArtifactBundleVersion":   engine.ReviewArtifactBundleVersion,
		"reviewResumeVersion":           1,
		"requestTimeoutOverrideVersion": 1,
		"providerIdentityVersion":       1,
		"backends":                      []string{"openai-compatible", "anthropic"},
		"primaryFallback":               true,
		"javaSemanticAnalysis":          true,
		"goAstAnalysis":                 true,
		"goDependencyContext":           true,
		"sourceSelectionVersion":        review.CurrentSelectionVersion,
		"nonJavaFallback":               true,
		"resume":                        true,
		"staticAnalysis": map[string]any{
			"modes":           []engine.ReviewMode{engine.ModeAI, engine.ModeStatic, engine.ModeAll},
			"languages":       languages,
			"rules":           staticanalysis.RuleIDs(),
			"rulesByLanguage": byLanguage,
		},
	}, stdioPath, out, errOut)
}

func showPrompt(rest []string, out, errOut io.Writer) int {
	if len(rest) == 0 || rest[0] != "show" {
		_, _ = fmt.Fprintln(errOut, "usage: marinadoreview prompts show --builtin review")
		return 2
	}
	fs := flag.NewFlagSet("prompts show", flag.ContinueOnError)
	fs.SetOutput(errOut)
	builtin := fs.String("builtin", commandReview, "built-in prompt name")
	if fs.Parse(rest[1:]) != nil || *builtin != commandReview || fs.NArg() != 0 {
		return 2
	}
	_, err := fmt.Fprintln(out, review.DefaultSystemPrompt())
	if err != nil {
		return 5
	}
	return 0
}

func executeNative(ctx context.Context, command string, a arguments, mode engine.ReviewMode,
	streams commandStreams,
) int {
	out, errOut := streams.out, streams.errOut
	a.mode = string(mode)
	var staticCWD string
	var err error
	if mode != engine.ModeAI {
		staticCWD, err = staticWorkingDirectory(a)
		if err != nil {
			_, _ = fmt.Fprintln(errOut, err)
			return 2
		}
	}
	if err := validateNativeDestination(command, a); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return 2
	}
	if command == commandArchive {
		return executeArchive(a, out, errOut)
	}
	if err := validateNativeInput(command, a); err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		return 2
	}
	if command == commandConfigInit {
		return executeConfigInit(a, out, errOut)
	}
	workflow := nativeWorkflow{
		args: a, read: readWorkflowInput(streams.in, a.maxBytes),
		fail: reportWorkflowFailure(ctx, errOut), out: out, errOut: errOut,
	}
	switch command {
	case commandPrepare, commandReview:
		return workflow.prepareReview(ctx, command, mode, staticCWD)
	case commandPlan:
		return workflow.buildPlan(ctx, mode, staticCWD)
	case commandRun:
		return workflow.runSavedPlan(ctx)
	case commandValidate:
		return workflow.validate(ctx)
	case commandCompatImport:
		return workflow.importDocument(ctx)
	default:
		return workflow.exportDocument(ctx)
	}
}

func validateNativeDestination(command string, a arguments) error {
	if a.maxBundleUniqueBytes != runstore.MaximumBundleBytes || a.maxBundleParts != runstore.MaximumContentParts ||
		a.deadlineSeconds != defaultBundleDeadlineSeconds {
		return errors.New("bundle resource flags require --artifacts-dir")
	}
	if a.exportDir != "" {
		return errors.New(exportDirRequiresBundleArchive)
	}
	return validateArchivePaths(command, a)
}

func isFindingThreshold(severity staticanalysis.Severity) bool {
	switch severity {
	case staticanalysis.Warning, staticanalysis.Error, staticanalysis.Critical:
		return true
	default:
		return false
	}
}

func validateNativeInput(command string, a arguments) error {
	if a.failOn != "" && !isFindingThreshold(staticanalysis.Severity(a.failOn)) {
		return errors.New("--fail-on must be warning, error or critical")
	}
	if command == commandRun && changesSavedPlan(a) {
		return errors.New("run uses a fixed plan; use plan to change providers, routing, prompt or budgets")
	}
	stdinUsers := 0
	for _, p := range []string{a.input, a.document, a.modelOutput, a.promptFile, a.taskFile, a.apiKeyFile} {
		if p == stdioPath {
			stdinUsers++
		}
	}
	if stdinUsers > 1 || a.apiKeyFile == stdioPath {
		return errors.New("stdin can supply only one JSON or prompt document; " +
			"use a private token file or environment variable")
	}
	if err := validateNativeFormat(command, a.format); err != nil {
		return err
	}
	if a.batchIndex < 0 || a.eventsFile == stdioPath {
		return errors.New("invalid batch index or event output path")
	}
	return nil
}

func validateNativeFormat(command, format string) error {
	if format != formatNative && format != formatMarinaV3 {
		return errors.New("unsupported output format")
	}
	if format == formatMarinaV3 {
		switch command {
		case commandPrepare, commandConfigInit, commandCompatImport:
			return errors.New("this command creates a native document; export a plan or result for Marina")
		}
	}
	return nil
}

func changesSavedPlan(a arguments) bool {
	overrides := []string{a.provider, a.profile, a.fallback, a.baseURL, a.model, a.systemPrompt, a.promptFile, a.taskFile}
	return slices.ContainsFunc(overrides, func(value string) bool { return value != "" }) ||
		a.noFallback || a.contextLength != 0 || a.maxOutput != 0
}

func executeArchive(a arguments, out, errOut io.Writer) int {
	archive, err := engine.ExportArchiveWithRouteCheck(a.runDir, archiveRouteCheck(a))
	if err != nil {
		_, _ = fmt.Fprintln(errOut, err)
		var conflict *engine.ConfigurationError
		if errors.As(err, &conflict) || errors.Is(err, runstore.ErrSharedWriterLock) {
			return 2
		}
		return 5
	}
	if a.output != "" && a.output != stdioPath {
		if err = archive.Write(a.output); err != nil {
			_, _ = fmt.Fprintln(errOut, "output could not be written")
			return 5
		}
		return 0
	}
	return outputValue(archive, a.output, out, errOut)
}

func executeConfigInit(a arguments, out, errOut io.Writer) int {
	path, e := configPath(a.config)
	if e == nil {
		e = config.Init(path)
	}
	if e != nil {
		_, _ = fmt.Fprintln(errOut, e)
		return 2
	}
	value := struct {
		Config string `json:"config"`
	}{Config: path}
	return outputValue(value, a.output, out, errOut)
}

const (
	commandReview                     = "review"
	commandArchive                    = "archive"
	commandPlan                       = "plan"
	commandRun                        = "run"
	commandPrepare                    = "prepare"
	commandValidate                   = "validate"
	commandConfig                     = "config"
	commandConfigInit                 = "config-init"
	configInitAction                  = "init"
	commandCompatImport               = "compat-import"
	commandCompatExport               = "compat-export"
	stdioPath                         = "-"
	exportDirRequiresBundleArchive    = "--export-dir requires archive --artifacts-dir"
	formatMarinaV3                    = "marina-v3"
	formatNative                      = "native"
	kindReviewDocument                = engine.DocumentKind
	kindReviewSnapshot                = engine.SnapshotKind
	jsonSchemaVersion                 = "schemaVersion"
	statusComplete                    = "complete"
	statusPartial                     = "partial"
	statusFailed                      = "failed"
	statusCanceled                    = "canceled"
	statusDeadlineExceeded            = "deadline_exceeded"
	reasonProviderConfigurationFailed = "provider_configuration_failed"
	reasonPromptInvalid               = "prompt_invalid"
	reasonPlanningFailed              = "planning_failed"
	reasonRequestOutcomeUnknown       = "request_outcome_unknown"
)
