//go:build !darwin

package cli

func volumePathsAlias(_, _, _ string) bool { return false }
