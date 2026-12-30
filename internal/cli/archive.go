// Package cli keeps command parsing and process exit policy separate from review execution.
package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

func validateArchivePaths(command string, a arguments) error {
	if a.archiveOutput != "" && command != "run" && command != "review" {
		return errors.New("--archive-output requires run or review")
	}
	if command == "archive" && a.runDir == "" && a.artifactsDir == "" {
		return errors.New("archive requires --run-dir")
	}
	if a.archiveOutput == "-" {
		return errors.New("execution archive requires a private output file")
	}
	return nil
}

func archivePathsAlias(left, right string) bool {
	if left == right {
		return true
	}
	leftFile, leftErr := os.Stat(left)
	rightFile, rightErr := os.Stat(right)
	if leftErr == nil && rightErr == nil && os.SameFile(leftFile, rightFile) {
		return true
	}
	leftParent, leftInfo := existingArchiveParent(left)
	_, rightInfo := existingArchiveParent(right)
	return leftInfo != nil && rightInfo != nil && os.SameFile(leftInfo, rightInfo) && volumePathsAlias(leftParent, left, right)
}

func existingArchiveParent(path string) (string, os.FileInfo) {
	for path = filepath.Dir(path); ; path = filepath.Dir(path) {
		info, err := os.Stat(path)
		if err == nil && info.IsDir() {
			return path, info
		}
		if !errors.Is(err, os.ErrNotExist) || path == filepath.Dir(path) {
			return "", nil
		}
	}
}

func physicalArchivePath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		directory, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Resolve links before cleaning parent references such as alias/../state.json.
		path = directory + string(os.PathSeparator) + path
	}
	missing := []string{}
	for {
		resolved, err := filepath.EvalSymlinks(path)
		if err == nil {
			for i := len(missing) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, missing[i])
			}
			return resolved, nil
		}
		if !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return "", err
		}
		parent, name := filepath.Split(strings.TrimRight(path, string(os.PathSeparator)))
		if parent == "" || parent == path {
			return "", err
		}
		missing = append(missing, name)
		path = parent
	}
}
