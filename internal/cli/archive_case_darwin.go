package cli

import (
	"strings"

	"golang.org/x/sys/unix"
	"golang.org/x/text/unicode/norm"
)

func volumePathsAlias(directory, left, right string) bool {
	var volume unix.Statfs_t
	if err := unix.Statfs(directory, &volume); err == nil {
		switch unix.ByteSliceToString(volume.Fstypename[:]) {
		case "apfs", "hfs":
			// Unicode spelling can alias on these volumes even with case-sensitive names.
			left, right = norm.NFD.String(left), norm.NFD.String(right)
		}
	}
	return left == right || strings.EqualFold(left, right) && volumeCaseInsensitive(directory)
}

func volumeCaseInsensitive(directory string) bool {
	const pathconfCaseSensitive = 11 // _PC_CASE_SENSITIVE in Darwin's sys/unistd.h.
	caseSensitive, err := unix.Pathconf(directory, pathconfCaseSensitive)
	return err == nil && caseSensitive == 0
}
