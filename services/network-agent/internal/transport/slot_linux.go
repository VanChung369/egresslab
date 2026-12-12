//go:build linux

package transport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// slotVariable tags a relay process, and every descendant that keeps its environment, with its owner.
// A scan for the tag finds what a lost or pending record cannot name.
const (
	slotVariable     = "EGRESSLAB_TRANSPORT_SLOT"
	slotSeparator    = "."
	slotTagParts     = 4
	maxEnvironBytes  = 1 << 20
	slotPollInterval = 20 * time.Millisecond
)

func slotPrefix(owner Owner) string {
	return owner.LabNamespace + slotSeparator + string(owner.Role) + slotSeparator
}

func slotTag(owner Owner) string {
	return slotPrefix(owner) + owner.Generation + slotSeparator + owner.ProfileID
}

func parseSlotTag(tag string) (Owner, bool) {
	parts := strings.Split(tag, slotSeparator)
	if len(parts) != slotTagParts {
		return Owner{}, false
	}
	owner := Owner{ProfileID: parts[3], LabNamespace: parts[0], Generation: parts[2], Role: HopRole(parts[1])}
	return owner, owner.Valid() && slotTag(owner) == tag
}

// tagCommand adds owner's tag; a command that already names the variable is refused.
func tagCommand(command childCommand, owner Owner) error {
	if command.cmd == nil || slices.ContainsFunc(command.cmd.Env, func(entry string) bool {
		return strings.HasPrefix(entry, slotVariable+"=")
	}) {
		return ErrChildCommand
	}
	command.cmd.Env = append(command.cmd.Env, slotVariable+"="+slotTag(owner))
	return nil
}

// slotScan finds tagged processes of the uid relays run as.
type slotScan struct {
	uid uint32
}

type slotProcess struct {
	dir int
	tag string
}

func closeSlotProcesses(found []slotProcess) {
	for _, process := range found {
		syscall.Close(process.dir)
	}
}

// find returns, with their /proc descriptors open, the processes whose tag starts with prefix. A process
// of the uid whose environment cannot be read fails the scan, so a partial scan never reads as empty.
func (s slotScan) find(prefix string) ([]slotProcess, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, ErrProcessIdentity
	}
	var found []slotProcess
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		process, err := s.candidate(pid, prefix)
		if err != nil {
			closeSlotProcesses(found)
			return nil, ErrProcessIdentity
		}
		if process.dir >= 0 {
			found = append(found, process)
		}
	}
	return found, nil
}

// candidate returns a descriptor of -1 for a process that is gone, not the uid's or untagged.
func (s slotScan) candidate(pid int, prefix string) (slotProcess, error) {
	none := slotProcess{dir: -1}
	path := filepath.Join(procRoot, strconv.Itoa(pid))
	dir, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return none, vanished(processError(err))
	}
	keep := false
	defer func() {
		if !keep {
			syscall.Close(dir)
		}
	}()
	state, start, err := readProcessStat(dir)
	if err != nil {
		return none, vanished(err)
	}
	ours, threads, err := s.status(dir)
	if err != nil || !ours {
		return none, vanished(err)
	}
	// A dead zombie holds no files; /proc hides its environment, as it does a leader's whose other threads
	// still run and hold them.
	if state == zombieState {
		if threads > 1 {
			return none, ErrProcessIdentity
		}
		return none, nil
	}
	environ, err := readProcessFileLimit(dir, "environ", maxEnvironBytes)
	if err != nil {
		return none, vanished(err)
	}
	tag, tagged := environTag(environ)
	if _, valid := parseSlotTag(tag); !tagged || !valid || !strings.HasPrefix(tag, prefix) {
		return none, nil
	}
	if err := confirmProcess(dir, start); err != nil {
		return none, vanished(err)
	}
	keep = true
	return slotProcess{dir: dir, tag: tag}, nil
}

// status reports whether the real or effective uid is the scan's, and the thread count. The uid comes
// from status: /proc/<pid> itself is root's while a process is not dumpable, as setpriv is between its
// uid change and exec.
func (s slotScan) status(dir int) (bool, int, error) {
	status, err := readProcessFile(dir, "status")
	if err != nil {
		return false, 0, err
	}
	var uids []string
	threads := 0
	for line := range strings.Lines(status) {
		key, value, _ := strings.Cut(line, ":")
		switch key {
		case "Uid":
			uids = strings.Fields(value)
		case "Threads":
			threads, _ = strconv.Atoi(strings.TrimSpace(value))
		}
	}
	if len(uids) < 2 || threads < 1 {
		return false, 0, ErrProcessIdentity
	}
	want := strconv.FormatUint(uint64(s.uid), 10)
	return uids[0] == want || uids[1] == want, threads, nil
}

func vanished(err error) error {
	if errors.Is(err, errProcessGone) {
		return nil
	}
	return err
}

func environTag(environ string) (string, bool) {
	for entry := range strings.SplitSeq(environ, "\x00") {
		if tag, found := strings.CutPrefix(entry, slotVariable+"="); found {
			return tag, true
		}
	}
	return "", false
}

// terminate stops every process carrying tag, SIGTERM and after the grace SIGKILL, through the
// descriptors the scan opened. Only a scan that finds none ends it.
func (s slotScan) terminate(ctx context.Context, tag string, grace time.Duration) error {
	deadline := time.Now().Add(grace)
	for {
		found, err := s.find(tag)
		if err != nil {
			return ErrChildStopUnconfirmed
		}
		if len(found) == 0 {
			return nil
		}
		sig := syscall.SIGTERM
		if !time.Now().Before(deadline) {
			sig = syscall.SIGKILL
		}
		for _, process := range found {
			if err == nil {
				err = signalProcess(process.dir, sig)
			}
		}
		closeSlotProcesses(found)
		if err != nil {
			return ErrChildStopUnconfirmed
		}
		select {
		case <-ctx.Done():
			return ErrChildStopUnconfirmed
		case <-time.After(slotPollInterval):
		}
	}
}
