//go:build linux

package transport

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"syscall"
	"testing"
	"time"
)

const (
	testDedicatedUID = 61001
	testDedicatedGID = 61002
	testOtherID      = 61003
	testCapNetRaw    = 13
	vfsCapRevision2  = 0x02000000
	vfsCapV2Bytes    = 20
)

var testSetprivPaths = []string{"/usr/bin/setpriv", "/usr/sbin/setpriv", "/bin/setpriv", "/sbin/setpriv"}

func requireRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("needs root: runs in a disposable Linux guest")
	}
}

func testLauncher(t *testing.T) Executable {
	t.Helper()
	for _, path := range testSetprivPaths {
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		launcher, err := systemExecutablePolicy.verifySystemTool(path)
		if err != nil {
			t.Fatalf("setpriv at %s refused: %v", path, err)
		}
		return launcher
	}
	t.Fatal("no setpriv")
	return Executable{}
}

func rootTarget(t *testing.T) (Executable, executableFixture) {
	t.Helper()
	f := newExecutableFixture(t)
	chmod(t, filepath.Dir(f.top), testFileMode)
	target, err := f.policy.verifyPinned(f.path, f.digest)
	if err != nil {
		t.Fatal(err)
	}
	return target, f
}

func testChildEnvironment(t *testing.T, mode string) []string {
	t.Helper()
	env, err := childEnvironment([]string{childModeVariable}, map[string]string{childModeVariable: mode})
	if err != nil {
		t.Fatal(err)
	}
	return env
}

func awaitExecuted(t *testing.T, record ProcessRecord) error {
	t.Helper()
	deadline := time.Now().Add(testWaitLimit)
	for time.Now().Before(deadline) {
		executed, err := verifyProcess(record, testDedicatedUID, testDedicatedGID)
		if executed {
			return err
		}
		if err != nil {
			t.Fatalf("child never ran the target: %v", err)
		}
		time.Sleep(testPollInterval)
	}
	t.Fatal("child never ran the target")
	return nil
}

func TestDedicatedIdentityVerified(t *testing.T) {
	requireRoot(t)
	launcher := testLauncher(t)
	target, _ := rootTarget(t)
	credentials := childCredentials{uid: testDedicatedUID, gid: testDedicatedGID}

	command, err := newChildCommand(launcher, target, credentials, []string{childModeVariable},
		map[string]string{childModeVariable: childModeWait}, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := startTestChild(t, command)
	record := c.record(testOwner(), target)

	if err := awaitProcess(context.Background(), record, testDedicatedUID, testDedicatedGID); err != nil {
		t.Fatalf("dedicated child refused: %v", err)
	}
	if err := awaitExecuted(t, record); err != nil {
		t.Fatalf("dedicated child refused once executed: %v", err)
	}
	if err := awaitProcess(context.Background(), record, testOtherID, testDedicatedGID); !errors.Is(err, ErrChildIdentity) {
		t.Fatalf("child accepted as another identity: %v", err)
	}
	otherExecutable := record
	otherExecutable.Executable.Inode++
	ctx, cancel := context.WithTimeout(context.Background(), testStopGrace)
	defer cancel()
	if err := awaitProcess(ctx, otherExecutable, testDedicatedUID, testDedicatedGID); !errors.Is(err, ErrChildIdentity) {
		t.Fatalf("dropped child accepted for an executable it does not run: %v", err)
	}
	if observation := inspectProcessRecord(record); observation.State != ResourcesPresent {
		t.Fatalf("live child observed as %+v", observation)
	}

	if err := c.stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state := classifyProcess(record); state != ResourcesAbsent {
		t.Fatalf("stopped child classified %d", state)
	}
}

func TestPrivilegeNegatives(t *testing.T) {
	requireRoot(t)
	launcher := testLauncher(t)
	target, _ := rootTarget(t)
	credentials := childCredentials{uid: testDedicatedUID, gid: testDedicatedGID}
	flags := privilegeDropFlags(credentials)

	replace := func(old, replacement string) []string {
		changed := slices.Clone(flags)
		changed[slices.Index(changed, old)] = replacement
		return changed
	}
	remove := func(flag string) []string {
		return slices.DeleteFunc(slices.Clone(flags), func(f string) bool { return f == flag })
	}

	for name, variant := range map[string][]string{
		"not dropped":         nil,
		"other UID":           replace("--reuid="+strconv.Itoa(testDedicatedUID), "--reuid="+strconv.Itoa(testOtherID)),
		"other GID":           replace("--regid="+strconv.Itoa(testDedicatedGID), "--regid="+strconv.Itoa(testOtherID)),
		"supplementary group": replace("--clear-groups", "--groups="+strconv.Itoa(testOtherID)),
		"bounding set kept":   remove("--bounding-set=-all"),
		"new privileges kept": remove("--no-new-privs"),
	} {
		t.Run(name, func(t *testing.T) {
			command := testChildCommand(target.path, childModeWait)
			cmd := command.cmd
			cmd.Env = testChildEnvironment(t, childModeWait)
			if variant != nil {
				cmd.Path = launcher.path
				cmd.Args = append(append([]string{launcher.path}, variant...), childArgumentSeparator, target.path)
			}
			c := startTestChild(t, command)
			record := c.record(testOwner(), target)

			if err := awaitExecuted(t, record); !errors.Is(err, ErrChildIdentity) {
				t.Fatalf("accepted: %v", err)
			}
			if err := c.stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			if state := classifyProcess(record); state != ResourcesAbsent {
				t.Fatalf("stopped child classified %d", state)
			}
		})
	}
}

func TestFileCapabilitiesRefused(t *testing.T) {
	requireRoot(t)
	f := newExecutableFixture(t)

	capability := make([]byte, vfsCapV2Bytes)
	binary.LittleEndian.PutUint32(capability[0:], vfsCapRevision2)
	binary.LittleEndian.PutUint32(capability[4:], 1<<testCapNetRaw)
	if err := syscall.Setxattr(f.path, fileCapabilityXattr, capability, 0); err != nil {
		if errors.Is(err, syscall.ENOTSUP) {
			t.Skip("file system without capability attributes")
		}
		t.Fatal(err)
	}

	executable, err := f.policy.verifyPinned(f.path, f.digest)
	requireRefused(t, "file capability", executable, err)
}
