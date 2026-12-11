//go:build windows || linux || darwin

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

const (
	maintenanceMarkerEnv = "EGRESSLAB_TEST_MAINTENANCE_MARKER"
	maintenanceReplyEnv  = "EGRESSLAB_TEST_MAINTENANCE_REPLY"
	maintenanceLingerEnv = "EGRESSLAB_TEST_MAINTENANCE_LINGER"
)

type maintenanceSnapshot struct {
	RuntimeID string `json:"runtime_id"`
	Authority struct {
		ID              string `json:"id"`
		PublicKeySHA256 string `json:"public_key_sha256"`
	} `json:"authority"`
	Reservations []json.RawMessage         `json:"reservations"`
	Maintenance  control.MaintenanceTicket `json:"maintenance"`
}

func TestMaintenanceChild(t *testing.T) {
	if os.Getenv(maintenanceLingerEnv) != "" {
		time.Sleep(time.Minute)
		return
	}

	marker := os.Getenv(maintenanceMarkerEnv)
	if marker == "" {
		return
	}

	var snapshot maintenanceSnapshot
	if err := json.NewDecoder(os.Stdin).Decode(&snapshot); err != nil {
		t.Fatal(err)
	}

	if !control.ValidRuntimeID(snapshot.RuntimeID) || snapshot.Authority.ID == "" ||
		snapshot.Authority.PublicKeySHA256 == "" || snapshot.Reservations == nil || len(snapshot.Reservations) != 0 ||
		snapshot.Maintenance.RuntimeID != snapshot.RuntimeID || snapshot.Maintenance.AuthorityID != snapshot.Authority.ID ||
		snapshot.Maintenance.PublicKeySHA256 != snapshot.Authority.PublicKeySHA256 {
		t.Fatal("invalid maintenance snapshot")
	}

	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(marker, data, 0o600); err != nil {
		t.Fatal(err)
	}

	receipt := control.MaintenanceReceipt{MaintenanceTicket: snapshot.Maintenance, State: control.MaintenanceSealed}

	switch os.Getenv(maintenanceReplyEnv) {
	case "fail":
		t.Fatal("the guest command failed")
	case "silent":
		os.Exit(0)
	case "lingering":
		lingerWithPipes(t, marker)
		printReceipt(t, receipt, "")
	case "lingering silent":
		lingerWithPipes(t, marker)
		os.Exit(0)
	case "forged":
		receipt.ID = "maintenance_" + strings.Repeat("0", 32)
		printReceipt(t, receipt, "")
	case "unsealed":
		receipt.State = "open"
		printReceipt(t, receipt, "")
	case "extra":
		printReceipt(t, receipt, "{}")
	case "repeated state":
		data, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		sealed := fmt.Sprintf(`"state":%q`, receipt.State)
		if !strings.Contains(string(data), sealed) {
			t.Fatal("no state in the receipt")
		}
		fmt.Fprintf(os.Stdout, `{"maintenance":%s}`+"\n", strings.Replace(string(data), sealed, `"state":"open",`+sealed, 1))
		os.Exit(0)
	case "unknown field":
		data, err := json.Marshal(map[string]any{"maintenance": map[string]any{"version": receipt.Version,
			"maintenance_id": receipt.ID, "runtime_id": receipt.RuntimeID, "authority_id": receipt.AuthorityID,
			"public_key_sha256": receipt.PublicKeySHA256, "state": receipt.State, "note": "x"}})
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(os.Stdout, "%s\n", data)
		os.Exit(0)
	default:
		printReceipt(t, receipt, "")
	}
}

func printReceipt(t *testing.T, receipt control.MaintenanceReceipt, trailer string) {
	data, err := json.Marshal(map[string]any{"state": "absent", "maintenance": receipt})
	if err != nil {
		t.Fatal(err)
	}

	fmt.Fprintf(os.Stdout, "%s\n%s", data, trailer)
	os.Exit(0)
}

// lingerWithPipes leaves a process holding this one's stdout and stderr, and adds its PID to a list next to
// the marker.
func lingerWithPipes(t *testing.T, marker string) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	descendant := exec.Command(executable, "-test.run=^TestMaintenanceChild$")
	descendant.Env = append(os.Environ(), maintenanceLingerEnv+"=1")
	descendant.Stdout, descendant.Stderr = os.Stdout, os.Stderr

	if err := descendant.Start(); err != nil {
		t.Fatal(err)
	}

	list, err := os.OpenFile(marker+".pids", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err == nil {
		_, err = fmt.Fprintln(list, descendant.Process.Pid)
		err = errors.Join(err, list.Close())
	}
	if err != nil {
		_ = descendant.Process.Kill()
		t.Fatal(err)
	}
}

// stopLingering kills every listed descendant; one that already ended is ignored.
func stopLingering(marker string) {
	data, _ := os.ReadFile(marker + ".pids")
	for _, field := range strings.Fields(string(data)) {
		if pid, err := strconv.Atoi(field); err == nil {
			if process, err := os.FindProcess(pid); err == nil {
				_ = process.Kill()
			}
		}
	}
}

func maintenanceCommand(t *testing.T, operation, runtimeID string) []string {
	t.Helper()

	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	return []string{"-approve", operation, runtimeID, executable, "-test.run=^TestMaintenanceChild$"}
}

func readMaintenanceMarker(t *testing.T, path string) maintenanceSnapshot {
	t.Helper()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var snapshot maintenanceSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}

	return snapshot
}

func maintenanceStatus(t *testing.T, h *harness) *control.MaintenanceTicket {
	t.Helper()

	h.mustRun("maintenance-status")

	var status struct {
		Maintenance *control.MaintenanceTicket `json:"maintenance"`
	}
	if err := json.Unmarshal(h.out.Bytes(), &status); err != nil {
		t.Fatal(err)
	}

	return status.Maintenance
}

func TestMaintenanceChildGetsOnlyPipes(t *testing.T) {
	child := maintenanceProcess([]string{os.Args[0]}, nil, os.Stdout, &boundedOutput{})

	for name, stream := range map[string]any{"stdin": child.Stdin, "stdout": child.Stdout, "stderr": child.Stderr} {
		if _, ok := stream.(*os.File); ok || stream == nil {
			t.Errorf("the child's %s is not a pipe to this process: %T", name, stream)
		}
	}
}

func TestMaintenanceChildDropsControllerSecrets(t *testing.T) {
	t.Setenv(secretenv.AgentToken, "agent-secret")
	t.Setenv(secretenv.ControlToken, "control-secret")

	child := maintenanceProcess([]string{os.Args[0]}, nil, os.Stdout, &boundedOutput{})
	if child.Env == nil {
		t.Fatal("the maintenance child inherits this process's environment")
	}
	for _, entry := range child.Env {
		if strings.HasPrefix(entry, secretenv.AgentToken+"=") || strings.HasPrefix(entry, secretenv.ControlToken+"=") {
			t.Fatal("the maintenance child receives a controller secret")
		}
	}
}

// A descendant holding the child's pipes delays the fence by at most maintenanceOutputWait, and only a
// complete receipt clears it.
func TestMaintenanceStopsWaitingForADescendant(t *testing.T) {
	h, _, reservationID := setupReleaseCLI(t)
	runtimeID := reservationList(t, h).Reservations[0].Owner.RuntimeID
	h.mustRun(releaseCommand("Ubuntu-A", reservationID)...)

	marker := filepath.Join(t.TempDir(), "maintenance-ran.json")
	t.Setenv(maintenanceMarkerEnv, marker)
	t.Cleanup(func() { stopLingering(marker) })

	wait := maintenanceOutputWait
	maintenanceOutputWait = 200 * time.Millisecond
	t.Cleanup(func() { maintenanceOutputWait = wait })

	timed := func(reply, operation string) error {
		t.Setenv(maintenanceReplyEnv, reply)
		started := time.Now()
		err := h.run(maintenanceCommand(t, operation, runtimeID)...)
		if elapsed := time.Since(started); elapsed > 15*time.Second {
			t.Fatalf("%s: waited %v for the descendant", reply, elapsed)
		}
		return err
	}

	err := timed("lingering silent", "with-runtime-maintenance")
	if labruntime.ErrorCode(err) != labops.CodeRuntimeMaintenancePending ||
		!strings.Contains(err.Error(), errMaintenanceReceipt.Error()) || maintenanceStatus(t, h) == nil {
		t.Fatalf("a guest command without a receipt: %v", err)
	}

	if err := timed("lingering", "resume-runtime-maintenance"); err != nil || maintenanceStatus(t, h) != nil {
		t.Fatalf("the sealed receipt did not clear the fence: %v", err)
	}
}

func TestMaintenanceRefusesDurableHold(t *testing.T) {
	h, _, reservationID := setupReleaseCLI(t)

	before := reservationList(t, h)
	if len(before.Reservations) != 1 {
		t.Fatal("expected a durable reservation")
	}

	runtimeID := before.Reservations[0].Owner.RuntimeID
	marker := filepath.Join(t.TempDir(), "maintenance-ran.json")
	t.Setenv(maintenanceMarkerEnv, marker)

	command := maintenanceCommand(t, "with-runtime-maintenance", runtimeID)

	if err := h.run(command...); !errors.Is(err, control.ErrRuntimeReservationsHeld) {
		t.Fatalf("maintenance with a hold: %v", err)
	}

	if _, err := os.Lstat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the maintenance child ran under a hold")
	}

	if after := reservationList(t, h); !reflect.DeepEqual(before, after) || maintenanceStatus(t, h) != nil {
		t.Fatal("refused maintenance changed the reservations or left a fence")
	}

	h.mustRun(releaseCommand("Ubuntu-A", reservationID)...)
	h.mustRun(command...)

	snapshot := readMaintenanceMarker(t, marker)
	if snapshot.RuntimeID != runtimeID || snapshot.Authority.ID != before.Authority.ID ||
		snapshot.Authority.PublicKeySHA256 != before.Authority.PublicKeySHA256 {
		t.Fatal("the maintenance snapshot changed identity")
	}

	if maintenanceStatus(t, h) != nil {
		t.Fatal("a sealed maintenance kept its fence")
	}
}

func TestMaintenanceFenceNeedsTheGuestReceipt(t *testing.T) {
	h, _, reservationID := setupReleaseCLI(t)

	listed := reservationList(t, h)
	runtimeID := listed.Reservations[0].Owner.RuntimeID
	h.mustRun(releaseCommand("Ubuntu-A", reservationID)...)

	// The host writes nothing to the journal around failed guest replies or the resume.
	journalPath := filepath.Join(h.dir, "egress-reservations.journal")
	journal, err := os.ReadFile(journalPath)
	if err != nil {
		t.Fatal(err)
	}

	unchanged := func(when string) {
		t.Helper()

		if after, err := os.ReadFile(journalPath); err != nil || !bytes.Equal(journal, after) {
			t.Fatalf("%s changed the journal: %v", when, err)
		}
	}

	marker := filepath.Join(t.TempDir(), "maintenance-ran.json")
	t.Setenv(maintenanceMarkerEnv, marker)
	t.Setenv(maintenanceReplyEnv, "fail")

	h.requireCode(labops.CodeRuntimeMaintenancePending, maintenanceCommand(t, "with-runtime-maintenance", runtimeID)...)

	ticket := maintenanceStatus(t, h)
	if ticket == nil || ticket.RuntimeID != runtimeID || readMaintenanceMarker(t, marker).Maintenance != *ticket {
		t.Fatalf("fence after a failed guest command: %+v", ticket)
	}

	unchanged("the failed guest command")

	reconnect := []string{"-approve", "-wsl-distro", "Ubuntu-A", "connect-tunnel", h.profile.ID, labNS, cliTestStage}
	h.mustRun(reconnect...)
	h.requireCode(labops.CodeRuntimeMaintenancePending, "-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
	h.requireCode(labops.CodeRuntimeMaintenancePending, "-approve", "untrust-runtime", runtimeID)
	h.requireCode(labops.CodeRuntimeMaintenancePending, "-approve", "abandon-runtime", runtimeID)
	h.requireCode(labops.CodeRuntimeMaintenancePending,
		maintenanceCommand(t, "with-runtime-maintenance", "runtime_"+strings.Repeat("f", 32))...)
	h.requireCode(labops.CodeRuntimeMaintenanceNotPending,
		maintenanceCommand(t, "resume-runtime-maintenance", "runtime_"+strings.Repeat("f", 32))...)

	for _, reply := range []string{"fail", "silent", "forged", "unsealed", "extra", "unknown field", "repeated state"} {
		t.Setenv(maintenanceReplyEnv, reply)

		// Each resume must run the guest command again: its marker is written anew.
		if err := os.Remove(marker); err != nil {
			t.Fatal(err)
		}

		h.requireCode(labops.CodeRuntimeMaintenancePending, maintenanceCommand(t, "resume-runtime-maintenance", runtimeID)...)

		if now := maintenanceStatus(t, h); now == nil || *now != *ticket || readMaintenanceMarker(t, marker).Maintenance != *ticket {
			t.Fatalf("%s: the fence or its ticket changed: %+v", reply, now)
		}

		unchanged(reply)
	}

	t.Setenv(maintenanceReplyEnv, "")
	h.mustRun(maintenanceCommand(t, "resume-runtime-maintenance", runtimeID)...)

	if maintenanceStatus(t, h) != nil {
		t.Fatal("the sealed receipt did not clear the fence")
	}

	h.requireCode(labops.CodeRuntimeMaintenanceNotPending, maintenanceCommand(t, "resume-runtime-maintenance", runtimeID)...)

	if err := h.run("-approve", "resume-runtime-maintenance", runtimeID); err == nil || !strings.Contains(err.Error(), "usage") {
		t.Fatalf("resume without a command: %v", err)
	}

	if err := h.run("resume-runtime-maintenance", runtimeID, "true"); err == nil || !strings.Contains(err.Error(), "requires -approve") {
		t.Fatalf("unapproved resume: %v", err)
	}

	unchanged("the resume")

	h.mustRun("-approve", "-wsl-distro", "Ubuntu-A", "reserve-egress", h.profile.ID, labNS)
}
