//go:build linux

package transport

import (
	"errors"
	"os"
	"syscall"
)

var ErrTrustRefused = errors.New("transport trust file refused")

const maxTrustBytes = 1 << 20

// verifyTrust checks the CA bundle a child will trust like an executable's chain, and pins its digest.
// The digest holds at start only: wstunnel reloads the file hourly, so afterwards only root ownership protects it.
func (p executablePolicy) verifyTrust(path, digest string) (FileIdentity, error) {
	if !digestPattern.MatchString(digest) {
		return FileIdentity{}, ErrTrustRefused
	}
	info, err := p.trustedChain(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return FileIdentity{}, ErrTrustRefused
	}

	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return FileIdentity{}, ErrTrustRefused
	}
	defer file.Close()

	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() > maxTrustBytes ||
		!digestMatches(file, opened.Size(), maxTrustBytes, digest) {
		return FileIdentity{}, ErrTrustRefused
	}

	again, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, again) || again.Mode() != opened.Mode() || again.Size() != opened.Size() ||
		!again.ModTime().Equal(opened.ModTime()) {
		return FileIdentity{}, ErrTrustRefused
	}
	stat, ok := opened.Sys().(*syscall.Stat_t)
	if !ok {
		return FileIdentity{}, ErrTrustRefused
	}
	return FileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}, nil
}
