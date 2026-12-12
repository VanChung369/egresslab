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
	rereads          = 25
	rereadWait       = 2 * time.Millisecond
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

// slotScan finds the processes of the account relays run as, by any of their uids or gids. The account
// runs nothing else, so one of its processes without a valid tag fails the scan, before anything is
// signalled: it may hold any slot's resources. Only tests set shared, for an account other processes
// use too; it skips untagged processes instead.
type slotScan struct {
	uid, gid uint32
	shared   bool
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
// of the account whose environment cannot be read fails the scan, so a partial scan never reads as empty.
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

// candidate returns a descriptor of -1 for a process that is gone, not the account's or another slot's.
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
	view, err := s.identify(dir)
	if err != nil || !view.ours {
		return none, vanished(err)
	}
	_, tagged := parseSlotTag(view.tag)
	if tagged && !strings.HasPrefix(view.tag, prefix) || !tagged && s.shared {
		return none, nil
	}
	if err := confirmProcess(dir, view.start); err != nil {
		return none, vanished(err)
	}
	if !tagged {
		return none, ErrProcessIdentity
	}
	keep = true
	return slotProcess{dir: dir, tag: view.tag}, nil
}

type accountProcess struct {
	ours  bool
	tag   string
	start uint64
}

// identify reads the tag of a live process of the account, again for a moment while it may be passing
// through exit or execve.
func (s slotScan) identify(dir int) (accountProcess, error) {
	for try := 0; ; try++ {
		view, passing, err := s.read(dir)
		if !passing || try == rereads {
			return view, err
		}
		time.Sleep(rereadWait)
	}
}

// read reports a process in passing: a zombie leader whose other threads are still exiting, or, for a
// strict scan, an empty environment, as inside execve or exit.
func (s slotScan) read(dir int) (accountProcess, bool, error) {
	state, start, err := readProcessStat(dir)
	if err != nil {
		return accountProcess{}, false, err
	}
	ours, threads, err := s.status(dir)
	if err != nil || !ours {
		return accountProcess{}, false, err
	}
	// A dead zombie holds no files; /proc hides its environment, as it does a leader's whose other
	// threads still run and hold them.
	if state == zombieState {
		if threads > 1 {
			return accountProcess{}, true, ErrProcessIdentity
		}
		return accountProcess{}, false, nil
	}
	environ, err := readProcessFileLimit(dir, "environ", maxEnvironBytes)
	tag, _ := environTag(environ)
	return accountProcess{ours: true, tag: tag, start: start}, err == nil && environ == "" && !s.shared, err
}

// status reports whether any of the uids or gids is the scan's, and the thread count. They come from
// status: /proc/<pid> itself is root's while a process is not dumpable, as setpriv is between its
// credential change and exec.
func (s slotScan) status(dir int) (bool, int, error) {
	status, err := readProcessFile(dir, "status")
	if err != nil {
		return false, 0, err
	}
	var uids, gids []string
	threads := 0
	for line := range strings.Lines(status) {
		key, value, _ := strings.Cut(line, ":")
		switch key {
		case "Uid":
			uids = strings.Fields(value)
		case "Gid":
			gids = strings.Fields(value)
		case "Threads":
			threads, _ = strconv.Atoi(strings.TrimSpace(value))
		}
	}
	if len(uids) != 4 || len(gids) != 4 || threads < 1 {
		return false, 0, ErrProcessIdentity
	}
	ours := slices.Contains(uids, strconv.FormatUint(uint64(s.uid), 10)) ||
		slices.Contains(gids, strconv.FormatUint(uint64(s.gid), 10))
	return ours, threads, nil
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
