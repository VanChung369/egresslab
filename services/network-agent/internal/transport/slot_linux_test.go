//go:build linux

package transport

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSlotTag(t *testing.T) {
	owner := testOwner()
	if parsed, valid := parseSlotTag(slotTag(owner)); !valid || parsed != owner {
		t.Fatalf("round trip: %+v %v", parsed, valid)
	}
	for _, tag := range []string{"", "a.b.c.d", slotTag(owner) + ".x", slotPrefix(owner)} {
		if _, valid := parseSlotTag(tag); valid {
			t.Errorf("%q accepted", tag)
		}
	}
	command := testChildCommand("/bin/true", childModeWait)
	command.cmd.Env = append(command.cmd.Env, slotVariable+"=x")
	if tagCommand(command, owner) == nil {
		t.Fatal("a command naming the tag was tagged")
	}
}

// The scan on a fake /proc: it only ever makes the record's Absent worse. Any of the account's uids or
// gids makes a process the account's, and one without a valid tag holds every slot.
func TestSlotScanStates(t *testing.T) {
	owner, uid, gid := testOwner(), testDedicatedUID, testDedicatedGID
	older, otherLab := owner, owner
	older.Generation = otherGeneration()
	otherLab.LabNamespace = "egresslab-lab-" + "ffffffffffffffff"
	status := func(u, g, threads int) string {
		return fmt.Sprintf("Name:\tfake\nUid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\nThreads:\t%d\n",
			u, u, u, u, g, g, g, g, threads)
	}
	tagged := func(o Owner) string { return "A=1\x00" + slotVariable + "=" + slotTag(o) + "\x00" }
	live := fakeStat('S', fakeStart)
	for name, tc := range map[string]struct {
		state, status, environ string
		shared                 bool
		want                   ResourceState
	}{
		"own tag":                    {live, status(uid, gid, 1), tagged(owner), false, ResourcesPresent},
		"own tag, gid only":          {live, status(0, gid, 1), tagged(owner), false, ResourcesPresent},
		"saved uid only":             {live, "Uid:\t0\t0\t" + fmt.Sprint(uid) + "\t0\nGid:\t0\t0\t0\t0\nThreads:\t1\n", "A=1\x00", false, ResourcesUnknown},
		"older generation":           {live, status(uid, gid, 1), tagged(older), false, ResourcesUnknown},
		"another slot":               {live, status(uid, gid, 1), tagged(otherLab), false, ResourcesAbsent},
		"untagged":                   {live, status(uid, gid, 1), "A=1\x00", false, ResourcesUnknown},
		"invalid tag":                {live, status(uid, gid, 1), slotVariable + "=x\x00", false, ResourcesUnknown},
		"empty environment":          {live, status(uid, gid, 1), "", false, ResourcesUnknown},
		"untagged, shared":           {live, status(uid, gid, 1), "A=1\x00", true, ResourcesAbsent},
		"another account":            {live, status(uid+1, gid+1, 1), "A=1\x00", false, ResourcesAbsent},
		"zombie":                     {fakeStat('Z', fakeStart), status(uid, gid, 1), "", false, ResourcesAbsent},
		"zombie leader":              {fakeStat('Z', fakeStart), status(uid, gid, 2), "", false, ResourcesUnknown},
		"status no threads":          {live, status(uid, gid, 0), tagged(owner), false, ResourcesUnknown},
		"status without uid":         {live, "Name:\tfake\n", tagged(owner), false, ResourcesUnknown},
		"status without gid":         {live, "Uid:\t0\t0\t0\t0\nThreads:\t1\n", tagged(owner), false, ResourcesUnknown},
		"environ unreadable":         {live, status(uid, gid, 1), "", false, ResourcesUnknown},
		"environ unreadable, shared": {live, status(uid, gid, 1), "", true, ResourcesUnknown},
		"invalid stat":               {"garbage", status(uid, gid, 1), tagged(owner), false, ResourcesUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			dir := fakeProcess(t, fakeProc(t), tc.state)
			writeProcFile(t, filepath.Join(dir, "status"), tc.status)
			writeProcFile(t, filepath.Join(dir, "environ"), tc.environ)
			if strings.HasPrefix(name, "environ unreadable") {
				replaceWithDir(t, filepath.Join(dir, "environ"))
			}
			scan := slotScan{uid: uint32(uid), gid: uint32(gid), shared: tc.shared}
			p := &managedProcess{binding: Binding{owner: owner}, store: store, scan: scan}
			if got := p.inspect(); got.State != tc.want {
				t.Fatalf("state %d, want %d", got.State, tc.want)
			}
		})
	}
}

// A process passing through execve or exit is read again for a moment: an empty environment until the
// kernel lays out the new one, a zombie leader until its other threads are gone.
func TestSlotScanReadsAProcessInPassingAgain(t *testing.T) {
	owner := testOwner()
	status := func(threads int) string {
		return fmt.Sprintf("Uid:\t%[1]d\t%[1]d\t%[1]d\t%[1]d\nGid:\t%[2]d\t%[2]d\t%[2]d\t%[2]d\nThreads:\t%[3]d\n",
			testDedicatedUID, testDedicatedGID, threads)
	}
	for name, tc := range map[string]struct {
		stat, status, file, next string
		want                     ResourceState
	}{
		"inside execve":   {fakeStat('S', fakeStart), status(1), "environ", slotVariable + "=" + slotTag(owner) + "\x00", ResourcesPresent},
		"threads exiting": {fakeStat('Z', fakeStart), status(2), "status", status(1), ResourcesAbsent},
	} {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			dir := fakeProcess(t, fakeProc(t), tc.stat)
			writeProcFile(t, filepath.Join(dir, "status"), tc.status)
			writeProcFile(t, filepath.Join(dir, "environ"), "")
			next := filepath.Join(dir, tc.file+".next")
			writeProcFile(t, next, tc.next)
			laid := make(chan error, 1)
			go func() {
				time.Sleep(2 * time.Millisecond)
				laid <- os.Rename(next, filepath.Join(dir, tc.file))
			}()
			p := &managedProcess{binding: Binding{owner: owner}, store: store, scan: slotScan{uid: testDedicatedUID, gid: testDedicatedGID}}
			got := p.inspect()
			if err := <-laid; err != nil {
				t.Fatal(err)
			}
			if got.State != tc.want {
				t.Fatalf("state %d, want %d", got.State, tc.want)
			}
		})
	}
}
