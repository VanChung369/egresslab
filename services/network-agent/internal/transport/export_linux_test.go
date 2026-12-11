//go:build linux

package transport

import (
	"context"
	"maps"
	"os"
	"slices"
	"testing"
)

// PinnedStart and StartPinnedForTest let the real-binary test in transport_test start a child the way
// K.E will: trust file and pinned executable verified, then setpriv to the dedicated test identity.
type PinnedStart struct {
	Binary      string
	Artifact    Artifact
	TrustFile   string
	TrustDigest string
	Launch      Launch
}

type PinnedChild struct {
	child  *child
	record ProcessRecord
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
	credentials := childCredentials{uid: testDedicatedUID, gid: testDedicatedGID}
	command, err := newChildCommand(testLauncher(t), target, credentials, s.Launch.Allowed, s.Launch.Values, s.Launch.Args)
	if err != nil {
		return PinnedChild{}, err
	}
	c, err := startChild(context.Background(), command)
	if err != nil {
		return PinnedChild{}, err
	}
	t.Cleanup(func() { _ = c.stop(context.Background()) })

	started := PinnedChild{child: c, record: c.record(testOwner(), target)}
	return started, awaitProcess(context.Background(), started.record, testDedicatedUID, testDedicatedGID)
}

func (p PinnedChild) Alive() bool {
	return !p.child.exited() && classifyProcess(p.record) == ResourcesPresent
}

func (p PinnedChild) Stop() bool {
	return p.child.stop(context.Background()) == nil && classifyProcess(p.record) == ResourcesAbsent
}
