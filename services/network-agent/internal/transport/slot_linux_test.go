//go:build linux

package transport

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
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

// The scan on a fake /proc: it only ever makes the record's Absent worse.
func TestSlotScanStates(t *testing.T) {
	owner, uid := testOwner(), os.Getuid()
	older, otherLab := owner, owner
	older.Generation = otherGeneration()
	otherLab.LabNamespace = "egresslab-lab-" + "ffffffffffffffff"
	status := func(id, threads int) string {
		return fmt.Sprintf("Name:\tfake\nUid:\t%d\t%d\t%d\t%d\nThreads:\t%d\n", id, id, id, id, threads)
	}
	tagged := func(o Owner) string { return "A=1\x00" + slotVariable + "=" + slotTag(o) + "\x00" }
	for name, tc := range map[string]struct {
		state, status, environ string
		want                   ResourceState
	}{
		"untagged":           {fakeStat('S', fakeStart), status(uid, 1), "A=1\x00", ResourcesAbsent},
		"own tag":            {fakeStat('S', fakeStart), status(uid, 1), tagged(owner), ResourcesPresent},
		"older generation":   {fakeStat('S', fakeStart), status(uid, 1), tagged(older), ResourcesUnknown},
		"another slot":       {fakeStat('S', fakeStart), status(uid, 1), tagged(otherLab), ResourcesAbsent},
		"invalid tag":        {fakeStat('S', fakeStart), status(uid, 1), slotVariable + "=x\x00", ResourcesAbsent},
		"another uid":        {fakeStat('S', fakeStart), status(uid+1, 1), tagged(owner), ResourcesAbsent},
		"zombie":             {fakeStat('Z', fakeStart), status(uid, 1), tagged(owner), ResourcesAbsent},
		"zombie leader":      {fakeStat('Z', fakeStart), status(uid, 2), "", ResourcesUnknown},
		"status no threads":  {fakeStat('S', fakeStart), status(uid, 0), tagged(owner), ResourcesUnknown},
		"status without uid": {fakeStat('S', fakeStart), "Name:\tfake\n", tagged(owner), ResourcesUnknown},
		"environ unreadable": {fakeStat('S', fakeStart), status(uid, 1), "", ResourcesUnknown},
		"invalid stat":       {"garbage", status(uid, 1), tagged(owner), ResourcesUnknown},
	} {
		t.Run(name, func(t *testing.T) {
			store := testStore(t)
			dir := fakeProcess(t, fakeProc(t), tc.state)
			writeProcFile(t, filepath.Join(dir, "status"), tc.status)
			writeProcFile(t, filepath.Join(dir, "environ"), tc.environ)
			if name == "environ unreadable" {
				replaceWithDir(t, filepath.Join(dir, "environ"))
			}
			p := &managedProcess{binding: Binding{owner: owner}, store: store, scan: slotScan{uid: uint32(uid)}}
			if got := p.inspect(); got.State != tc.want {
				t.Fatalf("state %d, want %d", got.State, tc.want)
			}
		})
	}
}
