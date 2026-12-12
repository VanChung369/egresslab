//go:build linux

package transport

import (
	"errors"
	"slices"
	"syscall"
	"testing"
)

func testExecutables() (Executable, Executable) {
	return Executable{path: "/usr/bin/setpriv", identity: FileIdentity{Device: 1, Inode: 2}},
		Executable{path: "/opt/egresslab/transport/wstunnel", identity: FileIdentity{Device: 1, Inode: 3}}
}

func TestNewChildCommand(t *testing.T) {
	for _, inherited := range []string{"SSLKEYLOGFILE", "HTTP_PROXY", "LD_PRELOAD", testTrustVariable} {
		t.Setenv(inherited, "/inherited")
	}
	launcher, target := testExecutables()
	values := map[string]string{testTrustVariable: "/relay/ca.pem"}

	command, err := newChildCommand(launcher, target, childCredentials{uid: 61001, gid: 61002},
		[]string{testTrustVariable}, values, []string{"client", "-L"})
	if err != nil {
		t.Fatal(err)
	}
	cmd := command.cmd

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
		cmd.SysProcAttr.Pdeathsig != syscall.SIGKILL ||
		cmd.SysProcAttr.Credential != nil {
		t.Fatalf("unexpected command %+v", cmd)
	}
	wantEnv := []string{"HOME=/nonexistent", "LANG=C", "LC_ALL=C", testTrustVariable + "=/relay/ca.pem"}
	if !slices.Equal(cmd.Env, wantEnv) {
		t.Fatalf("environment %q", cmd.Env)
	}

	command, err = newChildCommand(launcher, target, childCredentials{uid: 61001, gid: 61002}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(command.cmd.Env, wantEnv[:3]) {
		t.Fatalf("base environment %q", command.cmd.Env)
	}
}

func TestNewChildCommandRefusals(t *testing.T) {
	launcher, target := testExecutables()
	credentials := childCredentials{uid: 61001, gid: 61002}
	trust := []string{testTrustVariable}

	for name, tc := range map[string]struct {
		launcher, target Executable
		credentials      childCredentials
		allowed          []string
		values           map[string]string
		args             []string
		environment      bool
	}{
		"no launcher":         {Executable{}, target, credentials, nil, nil, nil, false},
		"no target":           {launcher, Executable{}, credentials, nil, nil, nil, false},
		"unverified launcher": {Executable{path: launcher.path}, target, credentials, nil, nil, nil, false},
		"unverified target":   {launcher, Executable{path: target.path}, credentials, nil, nil, nil, false},
		"root UID":            {launcher, target, childCredentials{0, 61002}, nil, nil, nil, false},
		"root GID":            {launcher, target, childCredentials{61001, 0}, nil, nil, nil, false},
		"unset UID":           {launcher, target, childCredentials{unsetChildID, 61002}, nil, nil, nil, false},
		"unset GID":           {launcher, target, childCredentials{61001, unsetChildID}, nil, nil, nil, false},
		"zero credentials":    {launcher, target, childCredentials{}, nil, nil, nil, false},
		"NUL in argument":     {launcher, target, credentials, nil, nil, []string{"a\x00b"}, false},
		"key logging":         {launcher, target, credentials, []string{"SSLKEYLOGFILE"}, map[string]string{"SSLKEYLOGFILE": "/k"}, nil, true},
		"loader":              {launcher, target, credentials, []string{"LD_PRELOAD"}, map[string]string{"LD_PRELOAD": "/x.so"}, nil, true},
		"proxy":               {launcher, target, credentials, []string{"HTTP_PROXY"}, map[string]string{"HTTP_PROXY": "http://p"}, nil, true},
		"not allowed":         {launcher, target, credentials, nil, map[string]string{testTrustVariable: "/ca.pem"}, nil, true},
		"duplicate allowed":   {launcher, target, credentials, []string{testTrustVariable, testTrustVariable}, nil, nil, true},
		"NUL in value":        {launcher, target, credentials, trust, map[string]string{testTrustVariable: "/a\x00b"}, nil, true},
		"newline in value":    {launcher, target, credentials, trust, map[string]string{testTrustVariable: "/a\nHTTP_PROXY=x"}, nil, true},
	} {
		command, err := newChildCommand(tc.launcher, tc.target, tc.credentials, tc.allowed, tc.values, tc.args)
		if !errors.Is(err, ErrChildCommand) || errors.Is(err, ErrChildEnvironment) != tc.environment || command.cmd != nil {
			t.Errorf("%s: accepted or refused for another reason (%v)", name, err)
		}
	}
}
