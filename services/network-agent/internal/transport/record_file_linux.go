//go:build linux

package transport

import (
	"errors"
	"io"
	"os"
	"syscall"
)

// The same rules as the agent's private files (one for M to merge): written whole to a temporary file,
// then linked (never replacing) or renamed into place, owner-only, and the folder synced.
const (
	recordFileMode os.FileMode = 0o600
	recordDirMode  os.FileMode = 0o700
	ownerOnlyBits  os.FileMode = 0o077
	maxRecordBytes             = 4096
	recordTempGlob             = ".egresslab-record-*.tmp"
	recordSuffix               = ".json"
)

// recordFolder is a folder held open from the first check: its path must name the held folder at every
// access, so one removed, renamed or replaced, even by an empty folder of the right owner and mode,
// fails. Holding it also keeps its inode number from being reused meanwhile.
type recordFolder struct {
	dir      string
	held     *os.File
	identity os.FileInfo
}

// openRecordFolder returns the open error as is, so a caller can tell a missing folder.
func openRecordFolder(dir string) (recordFolder, error) {
	held, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return recordFolder{}, err
	}
	identity, err := held.Stat()
	folder := recordFolder{dir: dir, held: held, identity: identity}
	if err == nil {
		err = folder.check()
	}
	if err != nil {
		held.Close()
		return recordFolder{}, ErrRecordInvalid
	}
	return folder, nil
}

func (f recordFolder) check() error {
	info, err := checkRecordDir(f.dir)
	if err != nil || f.identity == nil || !os.SameFile(info, f.identity) {
		return ErrRecordInvalid
	}
	return nil
}

func (f recordFolder) close() error {
	if f.held == nil {
		return nil
	}
	return f.held.Close()
}

// within runs change in the held folder; one swapped before or during the change fails it.
func (f recordFolder) within(change func() error) error {
	if err := f.check(); err != nil {
		return err
	}
	return errors.Join(change(), f.check())
}

// publishRecordFile never creates the folder: a store that vanished stays visibly gone.
func publishRecordFile(folder recordFolder, path string, data []byte, publish func(tmp, path string) error) error {
	return folder.within(func() error {
		tmp, err := os.CreateTemp(folder.dir, recordTempGlob)
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())

		_, writeErr := tmp.Write(data)
		if err := errors.Join(tmp.Chmod(recordFileMode), writeErr, tmp.Sync(), tmp.Close()); err != nil {
			return err
		}
		if err := publish(tmp.Name(), path); err != nil {
			return err
		}
		if err := folder.held.Sync(); !errors.Is(err, syscall.EINVAL) && !errors.Is(err, errors.ErrUnsupported) {
			return err
		}
		return nil
	})
}

func checkRecordDir(dir string) (os.FileInfo, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm()&ownerOnlyBits != 0 || stat.Uid != uint32(os.Geteuid()) {
		return nil, ErrRecordInvalid
	}
	return info, nil
}

// readRecordFile wraps os.ErrNotExist only for an absent file in the held folder; a folder missing or
// swapped, like anything else unreadable, is ErrRecordInvalid.
func readRecordFile(folder recordFolder, path string) ([]byte, error) {
	if folder.check() != nil {
		return nil, ErrRecordInvalid
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// No record proves nothing if the folder was removed or replaced meanwhile.
		if folder.check() != nil {
			return nil, ErrRecordInvalid
		}
		return nil, err
	}
	if err != nil || !info.Mode().IsRegular() {
		return nil, ErrRecordInvalid
	}
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, ErrRecordInvalid
	}
	defer file.Close()

	opened, err := file.Stat()
	if err != nil {
		return nil, ErrRecordInvalid
	}
	stat, ok := opened.Sys().(*syscall.Stat_t)
	if !ok || !os.SameFile(info, opened) || opened.Mode().Perm()&ownerOnlyBits != 0 || stat.Uid != uint32(os.Geteuid()) {
		return nil, ErrRecordInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, maxRecordBytes+1))
	if err != nil || len(data) > maxRecordBytes || folder.check() != nil {
		return nil, ErrRecordInvalid
	}
	return data, nil
}
