package agent

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	recRetiring = "egresslab-lab-00000000000000b1"
	recHopOfIt  = "egresslab-hop-00000000000000b1"
	recLegacy   = "egresslab-lab-00000000000000b2"
	recNoID     = "egresslab-lab-00000000000000b3"
	recReplaced = "egresslab-lab-00000000000000b4"
)

// retiringRecoveryFixture adds, for dead owners: a nameless lab still held and its hop, a nameless legacy
// marker, a present lab whose marker records no identity, and a present lab replaced since.
func retiringRecoveryFixture(t *testing.T) (*recoveryFixture, *fakeIdentity) {
	t.Helper()

	f := newRecoveryFixture(t)
	id := fakeIdentityOf(f.manager)

	for _, name := range []string{recRetiring, recHopOfIt, recNoID, recReplaced} {
		f.present[name] = true
	}

	write := func(name string, pid int, identity *netnsIdentity) {
		m := *f.manager.markers
		m.pid, m.start = pid, "7"

		if err := m.write(name, identity); err != nil {
			t.Fatal(err)
		}
	}

	write(recRetiring, 103, id.recorded(recRetiring))
	write(recHopOfIt, 104, id.recorded(recHopOfIt))
	write(recNoID, 105, nil)
	write(recReplaced, 106, id.recorded(recReplaced))

	legacy := fmt.Sprintf(`{"version":1,"name":%q,"pid":107,"pid_start":"7","created_at":"2026-11-23T00:00:00Z"}`+"\n", recLegacy)
	if err := writePrivateFile(f.manager.markers.path(recLegacy), []byte(legacy)); err != nil {
		t.Fatal(err)
	}

	id.pin(recRetiring, true)
	delete(f.present, recRetiring)
	id.replace(recReplaced, true)

	f.tables = append(f.tables, "egresslab_ul_00000000000000b1", "egresslab_ul_00000000000000b2")

	return f, id
}

func TestRecoveryKeepsWhatMayLive(t *testing.T) {
	f, id := retiringRecoveryFixture(t)
	ctx := context.Background()

	items, err := f.recovery.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}

	got := states(items)
	for name, want := range map[string]string{
		recRetiring:                     LabStateRetiring,
		recHopOfIt:                      LabStateOrphan,
		recLegacy:                       LabStateUnproven,
		recNoID:                         LabStateUnproven,
		recReplaced:                     LabStateReplaced,
		"egresslab_ul_00000000000000b1": LabStateKeptTable,
		"egresslab_ul_00000000000000b2": LabStateKeptTable,
	} {
		if got[name] != want {
			t.Errorf("%s: %s, want %s", name, got[name], want)
		}
	}

	removed, err := f.recovery.Clean(ctx)
	if err == nil || !strings.Contains(err.Error(), "its lab "+recRetiring+" may still live") {
		t.Fatalf("hop of a retiring lab: %v", err)
	}

	for _, item := range removed {
		if item.Name != recOrphan && item.Name != recStale {
			t.Fatalf("removed %s (%s)", item.Name, item.State)
		}
	}

	for _, name := range []string{recHopOfIt, recNoID, recReplaced} {
		if !f.present[name] {
			t.Fatalf("%s deleted", name)
		}
	}

	for _, name := range []string{recRetiring, recLegacy, recNoID, recReplaced} {
		if _, marked, _ := f.manager.markers.read(name); !marked {
			t.Fatalf("marker of %s removed", name)
		}
	}

	// Once the lab is dead its marker is stale, and its hop goes too.
	id.pin(recRetiring, false)

	if _, err := f.recovery.Clean(ctx); err == nil || strings.Contains(err.Error(), "may still live") {
		t.Fatalf("second clean: %v", err)
	}

	if f.present[recHopOfIt] {
		t.Fatal("hop kept after its lab died")
	}

	if _, marked, _ := f.manager.markers.read(recRetiring); marked {
		t.Fatal("stale marker kept")
	}
}

// A stale marker is removed only with its namespace proven dead, under the lock.
func TestStaleMarkerNeedsDeathProof(t *testing.T) {
	f, id := retiringRecoveryFixture(t)
	ctx := context.Background()

	for _, name := range []string{recRetiring, recLegacy} {
		if err := f.recovery.removeStaleMarker(ctx, name); err == nil {
			t.Fatalf("%s removed without proof", name)
		}
	}

	id.pin(recRetiring, false)

	if err := f.recovery.removeStaleMarker(ctx, recRetiring); err != nil {
		t.Fatal(err)
	}
}

// Clean unlinks an orphan lab something still holds: it retires and its hop waits. A later Clean on the
// same manager settles it once dead, even with its marker gone meanwhile, and the hop goes.
func TestCleanFinishesItsOwnRetirement(t *testing.T) {
	for _, markerLost := range []bool{false, true} {
		t.Run(fmt.Sprint("marker lost ", markerLost), func(t *testing.T) {
			f := newRecoveryFixture(t)
			id := fakeIdentityOf(f.manager)
			ctx := context.Background()
			hop := hopNamespacePrefix + "00000000000000a1"

			f.manager.retireWait = 30 * time.Millisecond
			f.present[hop] = true

			m := *f.manager.markers
			m.pid, m.start = 108, "7"
			if err := m.write(hop, id.recorded(hop)); err != nil {
				t.Fatal(err)
			}

			id.pin(recOrphan, true)

			if _, err := f.recovery.Clean(ctx); err == nil || !strings.Contains(err.Error(), "its lab "+recOrphan) {
				t.Fatalf("first clean: %v", err)
			}

			if markerLost {
				if err := os.Remove(f.manager.markers.path(recOrphan)); err != nil {
					t.Fatal(err)
				}
			}

			for range 2 {
				items, err := f.recovery.Scan(ctx)
				got := states(items)
				if err != nil || got[recOrphan] != LabStateRetiring || got["egresslab_ul_00000000000000a1"] != LabStateKeptTable {
					t.Fatalf("scan while held: %v %v", got, err)
				}

				if _, err := f.recovery.Clean(ctx); err == nil || !f.present[hop] {
					t.Fatalf("hop deleted while its lab may live: %v", err)
				}
			}

			id.pin(recOrphan, false)
			_, _ = f.recovery.Clean(ctx)

			if _, retiring := f.manager.retiring[recOrphan]; retiring || f.present[hop] {
				t.Fatalf("retirement not finished: retiring %v, hop %v", retiring, f.present[hop])
			}

			if _, marked, _ := f.manager.markers.read(recOrphan); marked {
				t.Fatal("marker kept")
			}
		})
	}
}

// A directory at a nameless lab's marker path is unreadable, never an absent marker: its table stays.
func TestNonRegularMarkerIsUnreadable(t *testing.T) {
	f := newRecoveryFixture(t)
	const lab = "egresslab-lab-00000000000000c1"

	if err := os.Mkdir(f.manager.markers.path(lab), 0o700); err != nil {
		t.Fatal(err)
	}

	f.tables = append(f.tables, "egresslab_ul_00000000000000c1")

	items, err := f.recovery.Scan(context.Background())
	got := states(items)
	if err != nil || got[lab] != LabStateUnreadable || got["egresslab_ul_00000000000000c1"] != LabStateKeptTable {
		t.Fatalf("%v %v", got, err)
	}
}

// Clean settles only the retirements it started: one a tunnel or route left is that cleanup's to settle.
func TestCleanLeavesOthersRetirements(t *testing.T) {
	f := newRecoveryFixture(t)
	const lab = "egresslab-lab-00000000000000d1"

	f.present[lab] = true
	ownForTest(t, f.manager, lab)
	delete(f.present, lab)
	f.manager.retireLocked(lab)

	_, _ = f.recovery.Clean(context.Background())

	if _, retiring := f.manager.retiring[lab]; !retiring {
		t.Fatal("settled a retirement Clean did not start")
	}
}

// A name Clean unlinked, settled by someone else, then reused and retired again, is not Clean's.
func TestCleanLeavesAReusedName(t *testing.T) {
	f := newRecoveryFixture(t)
	id := fakeIdentityOf(f.manager)
	ctx := context.Background()

	f.manager.retireWait = 30 * time.Millisecond
	id.pin(recOrphan, true)
	_, _ = f.recovery.Clean(ctx)

	id.unpinAll()

	if err := f.manager.settleLocked(ctx, recOrphan); err != nil {
		t.Fatal(err)
	}

	f.present[recOrphan] = true
	ownForTest(t, f.manager, recOrphan)
	delete(f.present, recOrphan)
	f.manager.retireLocked(recOrphan)

	_, _ = f.recovery.Clean(ctx)

	if _, retiring := f.manager.retiring[recOrphan]; !retiring {
		t.Fatal("settled another retirement under a reused name")
	}
}

// A dangling link at the marker directory is unreadable; an absent directory holds no markers.
func TestMarkerNamesRefuseADanglingDirectory(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(dir, "netns")

	if err := os.Symlink(filepath.Join(dir, "nowhere"), link); err != nil {
		t.Skip("symlinks unavailable:", err)
	}

	if _, err := (&labMarkers{dir: link}).names(); err == nil {
		t.Fatal("dangling marker directory read as empty")
	}

	if names, err := (&labMarkers{dir: filepath.Join(dir, "absent")}).names(); err != nil || names != nil {
		t.Fatalf("absent directory: %v %v", names, err)
	}
}
