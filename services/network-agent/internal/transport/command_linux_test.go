//go:build linux

package transport

import (
	"errors"
	"slices"
	"testing"
)

func testExecutables() (Executable, Executable) {
	return Executable{path: "/usr/bin/setpriv", identity: FileIdentity{Device: 1, Inode: 2}},
		Executable{path: "/opt/egresslab/transport/wstunnel", identity: FileIdentity{Device: 1, Inode: 3}}
}

func TestNewChildCommand(t *testing.T) {
	launcher, target := testExecutables()
	env := []string{"HOME=/nonexistent", "LANG=C", "LC_ALL=C"}

	cmd, err := newChildCommand(launcher, target, childCredentials{uid: 61001, gid: 61002}, env, []string{"client", "-L"})
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		"/usr/bin/setpriv",
		"--reuid=61001", "--regid=61002", "--clear-groups", "--inh-caps=-all", "--ambient-caps=-all",
		"--bounding-set=-all", "--no-new-privs",
		"--", "/opt/egresslab/transport/wstunnel", "client", "-L",
	}
	if cmd.Path != launcher.path || !slices.Equal(cmd.Args, want) {
		t.Fatalf("got %q %q", cmd.Path, cmd.Args)
	}
	if cmd.Dir != childDirectory || cmd.Cancel != nil || cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setpgid ||
		cmd.SysProcAttr.Credential != nil {
		t.Fatalf("unexpected command %+v", cmd)
	}
	env[0] = "HOME=/changed"
	if cmd.Env[0] != "HOME=/nonexistent" {
		t.Fatal("environment shared with the caller")
	}
}

func TestNewChildCommandRefusals(t *testing.T) {
	launcher, target := testExecutables()
	credentials := childCredentials{uid: 61001, gid: 61002}
	env := []string{}

	for name, tc := range map[string]struct {
		launcher, target Executable
		credentials      childCredentials
		env, args        []string
	}{
		"no launcher":         {Executable{}, target, credentials, env, nil},
		"no target":           {launcher, Executable{}, credentials, env, nil},
		"unverified launcher": {Executable{path: launcher.path}, target, credentials, env, nil},
		"unverified target":   {launcher, Executable{path: target.path}, credentials, env, nil},
		"root UID":            {launcher, target, childCredentials{0, 61002}, env, nil},
		"root GID":            {launcher, target, childCredentials{61001, 0}, env, nil},
		"unset UID":           {launcher, target, childCredentials{unsetChildID, 61002}, env, nil},
		"unset GID":           {launcher, target, childCredentials{61001, unsetChildID}, env, nil},
		"inherited env":       {launcher, target, credentials, nil, nil},
		"NUL in argument":     {launcher, target, credentials, env, []string{"a\x00b"}},
		"zero credentials":    {launcher, target, childCredentials{}, env, nil},
	} {
		if cmd, err := newChildCommand(tc.launcher, tc.target, tc.credentials, tc.env, tc.args); !errors.Is(err, ErrChildCommand) || cmd != nil {
			t.Errorf("%s: accepted (%v)", name, err)
		}
	}
}
