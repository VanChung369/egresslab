//go:build linux

package transport

import (
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

var ErrExecutableRefused = errors.New("transport executable refused")

const (
	maxExecutableBytes  = 128 << 20
	fileCapabilityXattr = "security.capability"
	selfDescriptorDir   = "/proc/self/fd"
	rootDirectory       = "/"
	rootUID             = 0

	writableByOthers os.FileMode = 0o022
	executableBits   os.FileMode = 0o111
)

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

var elfMachines = map[string]elf.Machine{
	"amd64": elf.EM_X86_64,
	"arm64": elf.EM_AARCH64,
}

type Executable struct {
	path     string
	identity FileIdentity
}

type executablePolicy struct {
	owner    uint32
	top      string
	maxBytes int64
}

var systemExecutablePolicy = executablePolicy{owner: rootUID, top: rootDirectory, maxBytes: maxExecutableBytes}

func (p executablePolicy) verifyPinned(path, digest string) (Executable, error) {
	if !digestPattern.MatchString(digest) {
		return Executable{}, ErrExecutableRefused
	}
	return p.verify(path, func(file *os.File, size int64) bool {
		return digestMatches(file, size, p.maxBytes, digest)
	})
}

func digestMatches(file *os.File, size, limit int64, digest string) bool {
	sum := sha256.New()
	read, err := io.Copy(sum, io.LimitReader(file, limit+1))
	return err == nil && read == size && hex.EncodeToString(sum.Sum(nil)) == digest
}

func (p executablePolicy) verifyArtifact(path string, artifact Artifact, pageSize int) (Executable, error) {
	if !artifact.supportsPageSize(pageSize) {
		return Executable{}, ErrPageSizeUnsupported
	}
	return p.verifyPinned(path, artifact.Digest)
}

func (p executablePolicy) verifySystemTool(path string) (Executable, error) {
	return p.verify(path, func(*os.File, int64) bool { return true })
}

func (p executablePolicy) verify(path string, content func(*os.File, int64) bool) (Executable, error) {
	info, err := p.trustedChain(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&executableBits == 0 ||
		info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return Executable{}, ErrExecutableRefused
	}

	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Executable{}, ErrExecutableRefused
	}
	defer file.Close()

	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Size() > p.maxBytes ||
		!content(file, opened.Size()) || !compatibleELF(file) || fileCapabilitiesPresent(file) {
		return Executable{}, ErrExecutableRefused
	}

	again, err := os.Lstat(path)
	if err != nil || !os.SameFile(opened, again) || again.Mode() != opened.Mode() || again.Size() != opened.Size() ||
		!again.ModTime().Equal(opened.ModTime()) {
		return Executable{}, ErrExecutableRefused
	}

	stat, ok := opened.Sys().(*syscall.Stat_t)
	if !ok {
		return Executable{}, ErrExecutableRefused
	}
	return Executable{path: path, identity: FileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}}, nil
}

func (p executablePolicy) trustedChain(path string) (os.FileInfo, error) {
	top := filepath.Clean(p.top)
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == top ||
		(top != rootDirectory && !strings.HasPrefix(path, top+string(filepath.Separator))) {
		return nil, ErrExecutableRefused
	}

	var leaf os.FileInfo
	for current := path; ; current = filepath.Dir(current) {
		info, err := os.Lstat(current)
		if err != nil {
			return nil, ErrExecutableRefused
		}

		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Uid != p.owner || info.Mode().Perm()&writableByOthers != 0 {
			return nil, ErrExecutableRefused
		}

		if current == path {
			leaf = info
		} else if !info.IsDir() {
			return nil, ErrExecutableRefused
		}

		if current == top {
			return leaf, nil
		}
	}
}

func compatibleELF(file *os.File) bool {
	want, known := elfMachines[runtime.GOARCH]
	parsed, err := elf.NewFile(file)
	if !known || err != nil {
		return false
	}
	return parsed.Class == elf.ELFCLASS64 && parsed.Machine == want &&
		(parsed.Type == elf.ET_EXEC || parsed.Type == elf.ET_DYN)
}

func fileCapabilitiesPresent(file *os.File) bool {
	descriptor := filepath.Join(selfDescriptorDir, strconv.FormatUint(uint64(file.Fd()), 10))
	_, err := syscall.Getxattr(descriptor, fileCapabilityXattr, nil)
	return err == nil || !(errors.Is(err, syscall.ENODATA) || errors.Is(err, syscall.ENOTSUP))
}
