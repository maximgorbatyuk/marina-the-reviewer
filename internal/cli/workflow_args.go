package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/runstore"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/staticanalysis"
)

type arguments struct {
	ioArguments
	sourceArguments
	providerArguments
	bundleArguments
	mode, runID, passID, clusterID, failOn, stopBeforeAI string
}

type ioArguments struct {
	input, output, document, modelOutput, format string
	runDir, eventsFile, archiveOutput            string
	maxBytes                                     int64
	json, withUI                                 bool
	batchIndex                                   int
}

type sourceArguments struct {
	repo, base, start, head, baseSHA, startSHA, headSHA, taskFile string
}

type providerArguments struct {
	config, systemPrompt, promptFile, profile, fallback, baseURL, model, provider string
	apiKey, apiKeyEnv, apiKeyFile                                                 string
	noFallback                                                                    bool
	contextLength, maxOutput, requestTimeoutSeconds                               int
}

type bundleArguments struct {
	artifactsDir, exportDir         string
	maxBundleUniqueBytes            int64
	maxBundleParts, deadlineSeconds int
}

const defaultBundleDeadlineSeconds = 3600

func parseArguments(command string, args []string, errOut io.Writer) (arguments, error) {
	a := arguments{}
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.SetOutput(errOut)
	a.ioArguments.registerFlags(f)
	a.sourceArguments.registerFlags(f)
	a.providerArguments.registerFlags(f)
	a.bundleArguments.registerFlags(f)
	if supportsProviderOptions(command) {
		f.StringVar(&a.mode, "mode", "", "review mode: ai, all, or static (review only)")
		f.StringVar(&a.stopBeforeAI, "stop-before-ai-on", "", "stop all mode before AI on warning, error or critical")
	}
	if command == commandReview {
		f.BoolVar(&a.withUI, "with-ui", false, "save a static HTML report in ./tmp and open it in the default browser")
		f.Usage = func() {
			_, _ = fmt.Fprintln(errOut, "Usage of review:")
			f.PrintDefaults()
			_, _ = fmt.Fprintln(errOut, "\nNative review defaults to all. Marina v3 defaults to ai.\n"+
				"Static analysis reads .marinadoreview/config.toml from the working directory.\nExample config.toml:")
			_, _ = fmt.Fprint(errOut, staticanalysis.ConfigExample())
		}
	}
	f.StringVar(&a.runID, "run-id", "", "Marina run UUID")
	f.StringVar(&a.passID, "pass-id", "", "Marina pass UUID")
	f.StringVar(&a.clusterID, "cluster-id", "", "Marina cluster UUID")
	f.StringVar(&a.failOn, "fail-on", "", "CI finding threshold: warning, error or critical")
	if e := f.Parse(args); e != nil {
		return a, e
	}
	if f.NArg() != 0 || a.maxBytes < 1 || a.maxBytes > runstore.MaximumDocumentBytes {
		_, _ = fmt.Fprintln(errOut, "invalid positional argument or document byte limit")
		return a, errors.New("invalid arguments")
	}
	return a, nil
}

func (a *ioArguments) registerFlags(f *flag.FlagSet) {
	f.StringVar(&a.input, "input", "", "input JSON path or -")
	f.StringVar(&a.output, flagOutput, stdioPath, "output JSON path or -")
	f.StringVar(&a.document, "document", "", "shared Marina document JSON")
	f.StringVar(&a.modelOutput, "model-output", "", "model JSON or output archive")
	f.StringVar(&a.format, "format", formatNative, "native or marina-v3")
	f.StringVar(&a.runDir, "run-dir", "", "private resume directory")
	f.StringVar(&a.eventsFile, "events-file", "", "separate JSONL events path")
	f.StringVar(&a.archiveOutput, "archive-output", "", "private execution archive JSON path")
	f.Int64Var(&a.maxBytes, "max-document-bytes", runstore.MaximumDocumentBytes, "maximum input document size")
	f.BoolVar(&a.json, "json", false, "JSON output")
	f.IntVar(&a.batchIndex, "batch", 0, "one-based prepared batch index for Marina export")
}

func (a *sourceArguments) registerFlags(f *flag.FlagSet) {
	f.StringVar(&a.repo, "repo", ".", "repository path")
	f.StringVar(&a.base, "base", "origin/dev", "target Git revision")
	f.StringVar(&a.start, "start", "", "start revision")
	f.StringVar(&a.head, "head", "HEAD", "head Git revision")
	f.StringVar(&a.baseSHA, "base-sha", "", "exact base commit")
	f.StringVar(&a.startSHA, "start-sha", "", "exact start commit")
	f.StringVar(&a.headSHA, "head-sha", "", "exact head commit")
	f.StringVar(&a.taskFile, "task-file", "", "task context JSON file")
}

func (a *providerArguments) registerFlags(f *flag.FlagSet) {
	f.StringVar(&a.config, flagConfig, "", "provider configuration path")
	f.StringVar(&a.systemPrompt, "system-prompt", "", "review policy override")
	f.StringVar(&a.promptFile, "system-prompt-file", "", "review policy file")
	f.StringVar(&a.profile, "profile", "", "primary profile")
	f.StringVar(&a.provider, "provider", "", "provider identity: anthropic, openai, openrouter, xiaomi-mimo, "+
		"deepseek, groq, ollama or openai-compatible")
	f.StringVar(&a.fallback, "fallback-profile", "", "fallback profile")
	f.BoolVar(&a.noFallback, "no-fallback", false, "disable fallback")
	f.StringVar(&a.baseURL, "base-url", "", "primary API URL override")
	f.StringVar(&a.model, "model", "", "primary model override")
	f.StringVar(&a.apiKey, "api-key", "", "one-time primary API token")
	f.StringVar(&a.apiKeyEnv, "api-key-env", "", "primary API token environment variable")
	f.StringVar(&a.apiKeyFile, "api-key-file", "", "private primary API token file")
	f.IntVar(&a.contextLength, "context-length", 0, "primary context limit")
	f.IntVar(&a.requestTimeoutSeconds, "request-timeout-seconds", 0,
		"AI request timeout for primary and fallback; profile value or 3300 seconds by default")
	f.IntVar(&a.maxOutput, "max-output-tokens", 0, "primary output limit")
}

func (a *bundleArguments) registerFlags(f *flag.FlagSet) {
	f.StringVar(&a.artifactsDir, "artifacts-dir", "", "private version 2 artifact bundle and resume directory")
	f.StringVar(&a.exportDir, "export-dir", "", "new directory for a self-contained public bundle export")
	f.Int64Var(&a.maxBundleUniqueBytes, "max-bundle-unique-bytes", runstore.MaximumBundleBytes,
		"maximum unique bundle bytes")
	f.IntVar(&a.maxBundleParts, "max-bundle-parts", runstore.MaximumContentParts, "maximum unique bundle parts")
	f.IntVar(&a.deadlineSeconds, "deadline-seconds", defaultBundleDeadlineSeconds,
		"total bundle review deadline in seconds")
}

const (
	flagConfig = "config"
	flagOutput = "output"
)
