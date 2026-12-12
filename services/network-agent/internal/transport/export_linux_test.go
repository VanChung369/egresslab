//go:build linux

package transport

import (
	"context"
	"maps"
	"os"
	"slices"
	"testing"
)

// PinnedStart and StartPinnedForTest let the real-binary test in transport_test start a child through
// the managed instance: trust file and pinned executable verified, then setpriv to the dedicated test
// identity.
type PinnedStart struct {
	Binary      string
	Artifact    Artifact
	TrustFile   string
	TrustDigest string
	Launch      Launch
}

type PinnedChild struct {
	instance *managedProcess
}

func StartPinnedForTest(t *testing.T, s PinnedStart) (PinnedChild, error) {
	t.Helper()
	if !slices.Contains(slices.Collect(maps.Values(s.Launch.Values)), s.TrustFile) {
		return PinnedChild{}, ErrTrustRefused
	}
	if _, err := systemExecutablePolicy.verifyTrust(s.TrustFile, s.TrustDigest); err != nil {
		return PinnedChild{}, err
	}
	target, err := systemExecutablePolicy.verifyArtifact(s.Binary, s.Artifact, os.Getpagesize())
	if err != nil {
		return PinnedChild{}, err
	}
	owner := uniqueOwner(t)
	instance, err := newManagedProcess(Binding{owner: owner}, testStore(t), processSpec{
		launcher:    testLauncher(t),
		target:      target,
		credentials: childCredentials{uid: testDedicatedUID, gid: testDedicatedGID},
		launch:      s.Launch,
	})
	if err != nil {
		return PinnedChild{}, err
	}
	t.Cleanup(func() { _ = Retire(context.Background(), instance, owner) })
	return PinnedChild{instance}, PrepareAndStart(context.Background(), instance, owner)
}

func (p PinnedChild) Alive() bool {
	observed, err := p.instance.Inspect(context.Background())
	return err == nil && observed.State == ResourcesPresent && p.instance.Health(context.Background()) == nil
}

// Stop retires the instance: the slot must end empty.
func (p PinnedChild) Stop() bool {
	return Retire(context.Background(), p.instance, p.instance.owner()) == nil
}
