//go:build unix

package labruntime

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// limactlCandidates: Homebrew's and Lima's install locations. PATH is never searched: its first entry
// would choose what receives signed capabilities and configs.
var limactlCandidates = []string{"/opt/homebrew/bin/limactl", "/usr/local/bin/limactl"}

func resolveLimactl() (string, error) {
	for _, candidate := range limactlCandidates {
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue
		}

		if err := trustedExecutable(resolved); err != nil {
			return "", fmt.Errorf("%w: %s: %w", errLimaUntrusted, candidate, err)
		}

		return resolved, nil
	}

	return "", errLimaMissing
}

// trustedExecutable: a regular executable that root or this user owns, writable by neither group nor
// others, in directories they own that others cannot write (a sticky one excepted). Homebrew's files
// need not be root's, and an Intel Homebrew may leave its directories writable by the admin group.
func trustedExecutable(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return errors.New("not an executable file")
	}

	if info.Mode().Perm()&0o022 != 0 {
		return errors.New("writable by group or others")
	}

	uid := uint32(os.Getuid())

	for entry := path; ; entry = filepath.Dir(entry) {
		info, err := os.Lstat(entry)
		if err != nil {
			return err
		}

		stat, ok := info.Sys().(*syscall.Stat_t)
		switch {
		case !ok:
			return errors.New("cannot read ownership")
		case stat.Uid != 0 && stat.Uid != uid:
			return fmt.Errorf("%s is owned by UID %d", entry, stat.Uid)
		case info.Mode().Perm()&0o002 != 0 && !(info.IsDir() && info.Mode()&os.ModeSticky != 0):
			return fmt.Errorf("%s is writable by anyone", entry)
		}

		if entry == filepath.Dir(entry) {
			return nil
		}
	}
}
