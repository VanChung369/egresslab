//go:build linux

package transport

import (
	"errors"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

var ErrChildCommand = errors.New("transport child command refused")

const (
	childDirectory         = "/"
	childArgumentSeparator = "--"
	unsetChildID           = ^uint32(0)
	childArgumentForbidden = "\x00"
)

type childCredentials struct {
	uid uint32
	gid uint32
}

func (c childCredentials) valid() bool {
	return c.uid != 0 && c.gid != 0 && c.uid != unsetChildID && c.gid != unsetChildID
}

func privilegeDropFlags(credentials childCredentials) []string {
	return []string{
		"--reuid=" + strconv.FormatUint(uint64(credentials.uid), 10),
		"--regid=" + strconv.FormatUint(uint64(credentials.gid), 10),
		"--clear-groups",
		"--inh-caps=-all",
		"--ambient-caps=-all",
		"--bounding-set=-all",
		"--no-new-privs",
	}
}

func newChildCommand(launcher, target Executable, credentials childCredentials, env, args []string) (*exec.Cmd, error) {
	if launcher.path == "" || target.path == "" || launcher.identity == (FileIdentity{}) ||
		target.identity == (FileIdentity{}) || !credentials.valid() || env == nil {
		return nil, ErrChildCommand
	}
	for _, arg := range args {
		if strings.ContainsAny(arg, childArgumentForbidden) {
			return nil, ErrChildCommand
		}
	}

	argv := append([]string{launcher.path}, privilegeDropFlags(credentials)...)
	argv = append(argv, childArgumentSeparator, target.path)
	argv = append(argv, args...)

	return &exec.Cmd{
		Path:        launcher.path,
		Args:        argv,
		Env:         slices.Clone(env),
		Dir:         childDirectory,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true},
	}, nil
}
