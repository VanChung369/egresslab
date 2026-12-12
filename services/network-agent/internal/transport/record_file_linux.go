//go:build linux

package transport

import (
	"errors"
	"io"
	"os"
	"path/filepath"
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

// publishRecordFile never creates the folder: a store that vanished stays visibly gone.
func publishRecordFile(path string, data []byte, publish func(tmp, path string) error) error {
	dir := filepath.Dir(path)
	if _, err := checkRecordDir(dir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, recordTempGlob)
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
	folder, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = folder.Sync()
	if errors.Is(err, syscall.EINVAL) || errors.Is(err, errors.ErrUnsupported) {
		err = nil
	}
	return errors.Join(err, folder.Close())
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

// readRecordFile wraps os.ErrNotExist only for an absent file in a valid folder; a missing folder, like
// anything else unreadable, is ErrRecordInvalid.
func readRecordFile(path string) ([]byte, error) {
	folder, err := checkRecordDir(filepath.Dir(path))
	if err != nil {
		return nil, ErrRecordInvalid
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		// No record proves nothing if the folder was removed or replaced meanwhile.
		if again, recheck := checkRecordDir(filepath.Dir(path)); recheck != nil || !os.SameFile(folder, again) {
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
	if err != nil || len(data) > maxRecordBytes {
		return nil, ErrRecordInvalid
	}
	return data, nil
}
