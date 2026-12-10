package agent

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
)

// systemEnv is a system tool's whole environment: nothing of the helper's, such as LD_PRELOAD or a PATH,
// reaches it.
var systemEnv = []string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LANG=C", "LC_ALL=C"}

func systemCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.Env = slices.Clone(systemEnv)

	return cmd
}

var systemBinaryDirs = []string{"/usr/sbin", "/usr/bin", "/sbin", "/bin"}

// systemBinaryOwner, besides root, may own a system tool and the directories above it; tests set it.
var systemBinaryOwner uint32

func findSystemBinary(name string) (string, error) {
	return findExecutable(name, systemBinaryDirs)
}

// findExecutable takes the first executable file named name in dirs, which must then be trusted: one
// refused is an error, never a reason to look further. The path is returned as found, so a multi-call
// binary still sees the name it was called by.
func findExecutable(name string, dirs []string) (string, error) {
	for _, dir := range dirs {
		path := filepath.Join(dir, name)

		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			continue
		}

		if err := trustedSystemFile(path, systemBinaryOwner); err != nil {
			return "", fmt.Errorf("system %s executable %s: %w", name, path, err)
		}

		return path, nil
	}

	return "", fmt.Errorf("system %s executable not found", name)
}
