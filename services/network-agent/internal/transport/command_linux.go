//go:build linux

package transport

import (
	"errors"
	"os/exec"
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

// childCommand is what startChild takes, so code outside this package reaches it only through
// newChildCommand, which builds the environment from the adapter's fixed allowlist and values.
type childCommand struct {
	cmd *exec.Cmd
}

func newChildCommand(launcher, target Executable, credentials childCredentials, allowed []string,
	values map[string]string, args []string) (childCommand, error) {
	if launcher.path == "" || target.path == "" || launcher.identity == (FileIdentity{}) ||
		target.identity == (FileIdentity{}) || !credentials.valid() {
		return childCommand{}, ErrChildCommand
	}
	env, err := childEnvironment(allowed, values)
	if err != nil {
		return childCommand{}, errors.Join(ErrChildCommand, err)
	}
	for _, arg := range args {
		if strings.ContainsAny(arg, childArgumentForbidden) {
			return childCommand{}, ErrChildCommand
		}
	}

	argv := append([]string{launcher.path}, privilegeDropFlags(credentials)...)
	argv = append(argv, childArgumentSeparator, target.path)
	argv = append(argv, args...)

	return childCommand{&exec.Cmd{
		Path:        launcher.path,
		Args:        argv,
		Env:         env,
		Dir:         childDirectory,
		SysProcAttr: &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL},
	}}, nil
}
