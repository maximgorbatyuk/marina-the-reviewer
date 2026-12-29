package cli

import (
	"errors"
	"path/filepath"
)

func validateReviewOutputPaths(command string, a arguments) error {
	conflict, err := sameReviewDestination(a.output, a.eventsFile)
	if err != nil {
		return err
	}
	if conflict {
		return errors.New("result and events require separate files")
	}
	if a.runDir == "" || command != "review" && command != "run" {
		return nil
	}
	for _, name := range []string{"plan.json", "state.json", "events.jsonl", "writer.lock"} {
		protected := filepath.Join(a.runDir, name)
		for _, output := range []string{a.output, a.eventsFile} {
			conflict, err := sameReviewDestination(output, protected)
			if err != nil {
				return err
			}
			if conflict {
				return errors.New("result and events output require files separate from private run state")
			}
		}
	}
	return nil
}

func validateSavedPlanOutputPaths(a arguments) error {
	for _, output := range []string{a.output, a.eventsFile} {
		conflict, err := sameReviewDestination(output, a.input)
		if err != nil {
			return err
		}
		if conflict {
			return errors.New("result and events output require files separate from the saved plan")
		}
	}
	return nil
}

func sameReviewDestination(a, b string) (bool, error) {
	if a == "" || a == "-" || b == "" || b == "-" {
		return false, nil
	}
	left, err := physicalArchivePath(a)
	if err != nil {
		return false, errors.New("could not resolve review output paths")
	}
	right, err := physicalArchivePath(b)
	if err != nil {
		return false, errors.New("could not resolve review output paths")
	}
	return archivePathsAlias(left, right), nil
}
