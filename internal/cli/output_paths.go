package cli

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/maximgorbatyuk/marina-the-reviewer/internal/config"
	"github.com/maximgorbatyuk/marina-the-reviewer/internal/engine"
)

const (
	runPlanFile             = engine.PlanFileName
	runStateFile            = "state.json"
	runEventsFile           = "events.jsonl"
	writerLockFile          = "writer.lock"
	outputResolutionFailure = "could not resolve review output paths"
)

var runFiles = []string{runPlanFile, runStateFile, runEventsFile, writerLockFile}

func usesProviderConfig(command string) bool {
	switch command {
	case commandReview, commandPlan, commandRun, commandArchive:
		return true
	default:
		return false
	}
}

func validateReviewOutputPaths(command string, a arguments) error {
	inputs := []string{
		streamPath(a.input), streamPath(a.document), streamPath(a.modelOutput),
		streamPath(a.taskFile), streamPath(a.promptFile), a.apiKeyFile, a.config,
	}
	if a.config == "" && (usesProviderConfig(command) || command == commandConfigInit) {
		// A missing default location is valid when this invocation needs no configured provider.
		if path, err := configPath(""); err == nil {
			inputs = append(inputs, path)
		}
	}
	outputs := []string{streamPath(a.output), a.eventsFile, a.archiveOutput}
	if err := guardStaticOutput(".", append(slices.Clone(outputs), a.exportDir)...); err != nil {
		return err
	}
	if err := validateOutputSeparation(command, a, inputs, outputs); err != nil {
		return err
	}
	return validateConfiguredCredentialPaths(command, a, outputs)
}

func validateOutputSeparation(command string, a arguments, inputs, outputs []string) error {
	for i, output := range outputs {
		if err := requireSeparatePath(output, append(inputs, outputs[:i]...)...); err != nil {
			return err
		}
	}
	if a.runDir != "" && (command == commandReview || command == commandRun || command == commandArchive) {
		if err := validateRunSeparation(command, a.runDir, inputs, outputs); err != nil {
			return err
		}
	}
	if a.artifactsDir == "" && a.exportDir == "" {
		return nil
	}
	return validateBundleOutputPaths(a, append(inputs, outputs...))
}

func validateRunSeparation(command, dir string, inputs, outputs []string) error {
	for _, output := range outputs {
		if output == "" {
			continue
		}
		if err := requireSeparateDirectory(output, dir); err != nil {
			return err
		}
	}
	runInputs := append(slices.Clone(inputs), outputs...)
	for _, name := range runFiles {
		path := filepath.Join(dir, name)
		protected := runInputs
		if command == commandRun && name == runPlanFile {
			// An existing run can be resumed directly from its saved plan.
			protected = protected[1:]
		}
		if err := requireSeparatePath(path, protected...); err != nil {
			return err
		}
		if err := guardStaticOutput(".", path); err != nil {
			return err
		}
	}
	return nil
}

func validateBundleOutputPaths(a arguments, protected []string) error {
	protected = append(protected, filepath.Join(".marinadoreview", "config.toml"))
	if a.artifactsDir != "" {
		for _, path := range protected {
			if err := validateBundleOutput(a.artifactsDir, path); err != nil {
				return err
			}
		}
	}
	if a.exportDir != "" {
		return validateExportDestination(a, protected)
	}
	return nil
}

func streamPath(path string) string {
	if path == "-" {
		return ""
	}
	return path
}

func validateConfiguredCredentialPaths(command string, a arguments, outputs []string) error {
	if !usesProviderConfig(command) {
		return nil
	}
	if a.artifactsDir == "" && a.runDir == "" &&
		!slices.ContainsFunc(outputs, func(path string) bool { return path != "" }) {
		return nil
	}
	path, err := configPath(a.config)
	if err != nil {
		return nil
	}
	for _, file := range config.FileCredentialPaths(path) {
		if err := validateCredentialOutputPaths(file, a); err != nil {
			return err
		}
	}
	return nil
}

func requireSeparateDirectory(output, directory string) error {
	path, err := physicalArchivePath(output)
	if err != nil {
		return errors.New(outputResolutionFailure)
	}
	root, err := physicalArchivePath(directory)
	if err != nil {
		return errors.New("could not resolve the private run directory")
	}
	if withinDirectory(path, root, archivePathsAlias) {
		return errors.New("an output file conflicts with the private run directory")
	}
	return nil
}

func validateExportDestination(a arguments, paths []string) error {
	destination, err := physicalArchivePath(a.exportDir)
	if err != nil {
		return errors.New("could not resolve the bundle export destination")
	}
	for _, path := range append(paths, a.artifactsDir) {
		if path == "" {
			continue
		}
		resolved, err := protectedArchivePath(path)
		if err != nil {
			return errors.New(outputResolutionFailure)
		}
		if resolved == "" {
			continue
		}
		if withinDirectory(destination, resolved, archivePathsAlias) ||
			withinDirectory(resolved, destination, archivePathsAlias) {
			return errors.New("the export directory requires a separate destination")
		}
	}
	return nil
}

func requireSeparatePath(path string, protected ...string) error {
	for _, input := range protected {
		conflict, err := sameReviewDestination(path, input)
		if err != nil {
			return err
		}
		if conflict {
			return errors.New("output paths must be separate from review inputs, other outputs and private state")
		}
	}
	return nil
}

func validateRouteOutputPaths(route config.Route, cfg config.Config, a arguments) error {
	providers := []config.ProviderSnapshot{route.Primary}
	if route.Fallback != nil {
		providers = append(providers, *route.Fallback)
	}
	for _, provider := range providers {
		var file string
		switch provider.Auth.Kind {
		case "file":
			file = provider.Auth.Name
		case "profile":
			file = cfg.Profiles[provider.Auth.Name].APIKeyFile
		}
		if err := validateCredentialOutputPaths(file, a); err != nil {
			return err
		}
	}
	return nil
}

func validateCredentialOutputPaths(file string, a arguments) error {
	if file == "" {
		return nil
	}
	for _, output := range []string{streamPath(a.output), a.eventsFile, a.archiveOutput} {
		if err := requireSeparatePath(output, file); err != nil {
			return err
		}
	}
	if a.artifactsDir != "" {
		if err := validateBundleOutput(a.artifactsDir, file); err != nil {
			return err
		}
	}
	if a.runDir != "" {
		for _, name := range runFiles {
			if err := requireSeparatePath(filepath.Join(a.runDir, name), file); err != nil {
				return err
			}
		}
	}
	if a.exportDir != "" {
		return validateExportDestination(a, []string{file})
	}
	return nil
}

func archiveRouteCheck(a arguments) func(config.Route) error {
	return func(route config.Route) error {
		destinations := arguments{
			ioArguments:     ioArguments{output: a.output},
			bundleArguments: bundleArguments{exportDir: a.exportDir, artifactsDir: a.artifactsDir},
		}
		// Profile file references were checked before opening the saved run.
		if err := validateRouteOutputPaths(route, config.Config{}, destinations); err != nil {
			return &engine.ConfigurationError{Message: err.Error()}
		}
		return nil
	}
}

func sameReviewDestination(output, protected string) (bool, error) {
	if output == "" || protected == "" {
		return false, nil
	}
	left, err := physicalArchivePath(output)
	if err != nil {
		return false, errors.New(outputResolutionFailure)
	}
	right, err := protectedArchivePath(protected)
	if err != nil {
		return false, errors.New(outputResolutionFailure)
	}
	return right != "" && archivePathsAlias(left, right), nil
}

func protectedArchivePath(path string) (string, error) {
	resolved, err := physicalArchivePath(path)
	if err != nil {
		// A writable path reaching the same cycle fails its own resolution.
		if _, statErr := os.Stat(path); errors.Is(statErr, syscall.ELOOP) {
			return "", nil
		}
	}
	return resolved, err
}
