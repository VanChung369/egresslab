//go:build unix

package agent

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const maxSystemLinks = 40

// trustedSystemFile resolves path one entry at a time, links included, and checks each entry it meets
// (see trustedSystemEntry), so nobody else can change what path names. It guards against a careless
// filesystem, not against root.
func trustedSystemFile(path string, owner uint32) error {
	links := 0
	_, err := resolveTrusted(path, owner, &links)

	return err
}

func resolveTrusted(path string, owner uint32, links *int) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%s is not absolute", path)
	}

	resolved := "/"
	if _, err := trustedSystemEntry(resolved, owner); err != nil {
		return "", err
	}

	// Not cleaned first: ".." after a link goes up from where the link led, as the kernel does.
	for _, name := range strings.Split(path, "/") {
		switch name {
		case "", ".":
			continue
		case "..":
			resolved = filepath.Dir(resolved)
			continue
		}

		entry := filepath.Join(resolved, name)

		info, err := trustedSystemEntry(entry, owner)
		if err != nil {
			return "", err
		}

		if info.Mode()&os.ModeSymlink == 0 {
			resolved = entry
			continue
		}

		if *links++; *links > maxSystemLinks {
			return "", errors.New("too many links")
		}

		target, err := os.Readlink(entry)
		if err != nil {
			return "", err
		}

		if !filepath.IsAbs(target) {
			target = resolved + "/" + target
		}

		if resolved, err = resolveTrusted(target, owner, links); err != nil {
			return "", err
		}
	}

	return resolved, nil
}

// trustedSystemEntry: owned by root (or owner); a directory or file writable by group or others is
// refused, except a sticky directory. A link's own mode means nothing.
func trustedSystemEntry(path string, owner uint32) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}

	stat, ok := info.Sys().(*syscall.Stat_t)
	mode := info.Mode()

	switch {
	case !ok:
		return nil, errors.New("cannot read ownership")
	case stat.Uid != 0 && stat.Uid != owner:
		return nil, fmt.Errorf("%s is owned by UID %d", path, stat.Uid)
	case mode&os.ModeSymlink == 0 && mode.Perm()&0o022 != 0 && !(mode.IsDir() && mode&os.ModeSticky != 0):
		return nil, fmt.Errorf("%s is writable by group or others", path)
	}

	return info, nil
}
