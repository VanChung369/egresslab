package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/strictjson"
)

func testRouteSocketRecord() routeSocketRecord {
	return routeSocketRecord{
		Generation:   "tunnelgen_" + strings.Repeat("1", 32),
		BootID:       "12345678-1234-1234-1234-123456789abc",
		Lab:          "egresslab-lab-0123456789abcdef",
		Hop:          "egresslab-hop-0123456789abcdef",
		RootIdentity: socketNamespaceInode{Dev: 4, Ino: 100},
		LabIdentity:  netnsIdentity{Dev: 4, Ino: 101, NSID: 1, Token: "egresslab-" + strings.Repeat("2", 32)},
		HopIdentity:  netnsIdentity{Dev: 4, Ino: 102, NSID: 2, Token: "egresslab-" + strings.Repeat("3", 32)},
		EntryPort:    41001,
		ExitPort:     41002,
	}
}

func TestRouteSocketRecordValidation(t *testing.T) {
	if !testRouteSocketRecord().valid() {
		t.Fatal("valid observation refused")
	}

	for name, change := range map[string]func(*routeSocketRecord){
		"empty generation":   func(r *routeSocketRecord) { r.Generation = "" },
		"invalid generation": func(r *routeSocketRecord) { r.Generation = "tunnelgen_short" },
		"invalid boot ID":    func(r *routeSocketRecord) { r.BootID = "unknown" },
		"invalid lab":        func(r *routeSocketRecord) { r.Lab = "../lab" },
		"wrong hop":          func(r *routeSocketRecord) { r.Hop = "egresslab-hop-ffffffffffffffff" },
		"missing root inode": func(r *routeSocketRecord) { r.RootIdentity.Ino = 0 },
		"invalid lab NSID":   func(r *routeSocketRecord) { r.LabIdentity.NSID = -1 },
		"invalid hop token":  func(r *routeSocketRecord) { r.HopIdentity.Token = "" },
		"root as lab":        func(r *routeSocketRecord) { r.LabIdentity.Ino = r.RootIdentity.Ino },
		"root as hop":        func(r *routeSocketRecord) { r.HopIdentity.Ino = r.RootIdentity.Ino },
		"same inode":         func(r *routeSocketRecord) { r.HopIdentity.Ino = r.LabIdentity.Ino },
		"same NSID":          func(r *routeSocketRecord) { r.HopIdentity.NSID = r.LabIdentity.NSID },
		"same token":         func(r *routeSocketRecord) { r.HopIdentity.Token = r.LabIdentity.Token },
		"zero entry port":    func(r *routeSocketRecord) { r.EntryPort = 0 },
		"zero exit port":     func(r *routeSocketRecord) { r.ExitPort = 0 },
		"port collision":     func(r *routeSocketRecord) { r.ExitPort = r.EntryPort },
	} {
		t.Run(name, func(t *testing.T) {
			record := testRouteSocketRecord()
			change(&record)
			if record.valid() {
				t.Fatal("invalid observation accepted")
			}
		})
	}
}

func TestRouteSocketMarkerVersions(t *testing.T) {
	record := testRouteSocketRecord()
	markers := testMarkers(t, 100, "7")
	base := labMarker{Name: record.Lab, PID: markers.pid, PIDStart: markers.start, CreatedAt: markers.now()}
	other := record.LabIdentity
	other.Ino++

	tests := []struct {
		name        string
		version     int
		id          *netnsIdentity
		observation *routeSocketRecord
		valid       bool
	}{
		{"legacy", legacyLabMarkerVersion, nil, nil, true},
		{"legacy with identity", legacyLabMarkerVersion, &record.LabIdentity, nil, false},
		{"legacy with observation", legacyLabMarkerVersion, nil, &record, false},
		{"version 2 before recording identity", labMarkerVersion, nil, nil, true},
		{"version 2 with identity", labMarkerVersion, &record.LabIdentity, nil, true},
		{"version 2 with v3 observation", labMarkerVersion, &record.LabIdentity, &record, false},
		{"version 3", routeSocketMarkerVersion, &record.LabIdentity, &record, true},
		{"version 3 with no observation", routeSocketMarkerVersion, &record.LabIdentity, nil, false},
		{"version 3 with no identity", routeSocketMarkerVersion, nil, &record, false},
		{"version 3 with mismatched identity", routeSocketMarkerVersion, &other, &record, false},
		{"unknown version", 4, &record.LabIdentity, &record, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			marker := base
			marker.Version, marker.Identity, marker.SocketObservation = tt.version, tt.id, tt.observation
			if err := markers.writeRecord(marker, writePrivateFile); err != nil {
				t.Fatal(err)
			}
			got, found, err := markers.read(record.Lab)
			if !tt.valid {
				if err == nil || found {
					t.Fatalf("invalid marker was accepted: %+v, %v", got, err)
				}
				return
			}
			if err != nil || !found || got.Version != tt.version || got.Name != record.Lab ||
				!sameRouteSocketRecord(got.SocketObservation, tt.observation) {
				t.Fatalf("unexpected marker: %+v, %v", got, err)
			}
		})
	}

	t.Run("lab observation copied to hop", func(t *testing.T) {
		marker := base
		marker.Name, marker.Identity = record.Hop, &record.HopIdentity
		marker.Version, marker.SocketObservation = routeSocketMarkerVersion, &record
		if err := markers.writeRecord(marker, writePrivateFile); err != nil {
			t.Fatal(err)
		}
		if _, found, err := markers.read(record.Hop); err == nil || found {
			t.Fatal("hop marker accepted a lab observation")
		}
	})
}

func TestRouteSocketMarkerReadback(t *testing.T) {
	ctx := context.Background()
	record := testRouteSocketRecord()
	markers := testMarkers(t, 100, "7")
	if err := markers.write(record.Lab, &record.LabIdentity); err != nil {
		t.Fatal(err)
	}
	if err := markers.write(record.Hop, &record.HopIdentity); err != nil {
		t.Fatal(err)
	}
	before, found, err := markers.read(record.Lab)
	if err != nil || !found {
		t.Fatalf("read original marker: %v", err)
	}
	hopBytes, err := os.ReadFile(markers.path(record.Hop))
	if err != nil {
		t.Fatal(err)
	}
	markers.now = func() time.Time { return before.CreatedAt.Add(time.Hour) }
	if err := markers.persistSocketObservation(ctx, record); err != nil {
		t.Fatal(err)
	}

	// A new reader can inspect the file even though only the original owner can update it.
	reader := &labMarkers{dir: markers.dir, pid: 101, start: "8"}
	got, found, err := reader.read(record.Lab)
	want := before
	want.Version, want.SocketObservation = routeSocketMarkerVersion, &record
	if err != nil || !found || !want.sameRecord(got) {
		t.Fatalf("marker or ownership metadata changed on readback: %+v, %v", got, err)
	}
	if got, err := os.ReadFile(markers.path(record.Hop)); err != nil || !bytes.Equal(got, hopBytes) {
		t.Fatalf("hop marker changed: %v", err)
	}
	if err := reader.persistSocketObservation(ctx, record); !errors.Is(err, errRouteSocketRecord) {
		t.Fatalf("another owner updated the observation: %v", err)
	}
	if err := markers.persistSocketObservation(ctx, record); err != nil {
		t.Fatalf("repeated observation refused: %v", err)
	}

	changed := record
	changed.EntryPort += 2
	after, err := os.ReadFile(markers.path(record.Lab))
	if err != nil {
		t.Fatal(err)
	}
	if err := markers.persistSocketObservation(ctx, changed); !errors.Is(err, errRouteSocketRecord) ||
		!strings.Contains(err.Error(), "observation changed within generation") {
		t.Fatalf("changed observation was accepted: %v", err)
	}
	if got, err := os.ReadFile(markers.path(record.Lab)); err != nil || !bytes.Equal(got, after) {
		t.Fatalf("refusal rewrote the lab marker: %v", err)
	}
	got.SocketObservation = &changed
	if want.sameRecord(got) {
		t.Fatal("changed observation compared equal")
	}

	changed.Generation = "tunnelgen_" + strings.Repeat("4", 32)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := markers.persistSocketObservation(canceled, changed); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled update was accepted: %v", err)
	}
	if got, err := os.ReadFile(markers.path(record.Lab)); err != nil || !bytes.Equal(got, after) {
		t.Fatalf("cancellation rewrote the lab marker: %v", err)
	}
	if err := markers.persistSocketObservation(ctx, changed); err != nil {
		t.Fatalf("new generation refused: %v", err)
	}
	want.SocketObservation = &changed
	if got, found, err := reader.read(record.Lab); err != nil || !found || !want.sameRecord(got) {
		t.Fatalf("new generation did not preserve ownership or update evidence: %+v, %v", got, err)
	}
}

func TestRouteSocketMarkerDuplicateKeys(t *testing.T) {
	record := testRouteSocketRecord()
	markers := testMarkers(t, 100, "7")
	marker := labMarker{Version: routeSocketMarkerVersion, Name: record.Lab, PID: markers.pid,
		PIDStart: markers.start, CreatedAt: markers.now(), Identity: &record.LabIdentity, SocketObservation: &record}
	data, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}

	for name, duplicate := range map[string]string{
		"top-level duplicate":       strings.Replace(string(data), `"version":3`, `"version":3,"version":3`, 1),
		"case-insensitive version":  strings.Replace(string(data), `"version":3`, `"version":3,"Version":3`, 1),
		"nested duplicate identity": strings.Replace(string(data), `"ino":101`, `"ino":101,"ino":101`, 1),
		"nested case collision":     strings.Replace(string(data), `"entry_port":41001`, `"entry_port":41001,"Entry_Port":41001`, 1),
		"legacy duplicate":          `{"version":1,"Version":2}`,
	} {
		t.Run(name, func(t *testing.T) {
			if err := writePrivateFile(markers.path(record.Lab), []byte(duplicate)); err != nil {
				t.Fatal(err)
			}
			if _, found, err := markers.read(record.Lab); !errors.Is(err, strictjson.ErrMembers) || found {
				t.Fatalf("duplicate JSON keys were not rejected as such: %v", err)
			}
		})
	}
}
