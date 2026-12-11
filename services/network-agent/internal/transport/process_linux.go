//go:build linux

package transport

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/procstatus"
)

var ErrChildIdentity = errors.New("transport child identity refused")

var errProcessGone = errors.New("transport process gone")

const (
	procRoot          = "/proc"
	bootIDPath        = "/proc/sys/kernel/random/boot_id"
	maxProcFileBytes  = 64 << 10
	zombieState       = 'Z'
	execVerifyTimeout = 2 * time.Second
	execPollInterval  = 10 * time.Millisecond
)

type processView struct {
	state      byte
	executable FileIdentity
	status     string
}

func readBootID() (string, error) {
	raw, err := os.ReadFile(bootIDPath)
	if err != nil {
		return "", ErrProcessIdentity
	}
	return parseBootID(string(raw))
}

func captureProcess(pid int) (ProcessIdentity, error) {
	boot, err := readBootID()
	if err != nil {
		return ProcessIdentity{}, err
	}

	dir, err := openProcessDir(pid)
	if err != nil {
		return ProcessIdentity{}, ErrProcessIdentity
	}
	defer syscall.Close(dir)

	_, start, err := readProcessStat(dir)
	if err != nil {
		return ProcessIdentity{}, ErrProcessIdentity
	}
	return ProcessIdentity{BootID: boot, PID: pid, StartTime: start}, nil
}

func inspectProcess(id ProcessIdentity) (processView, error) {
	if !id.valid() {
		return processView{}, ErrProcessIdentity
	}

	boot, err := readBootID()
	if err != nil {
		return processView{}, err
	}
	if boot != id.BootID {
		return processView{}, errProcessGone
	}

	dir, err := openProcessDir(id.PID)
	if err != nil {
		return processView{}, err
	}
	defer syscall.Close(dir)

	state, start, err := readProcessStat(dir)
	if err != nil {
		return processView{}, err
	}
	if start != id.StartTime {
		return processView{}, errProcessGone
	}

	view := processView{state: state}
	if state != zombieState {
		if view.executable, err = processExecutable(dir); err != nil {
			return processView{}, err
		}
		if view.status, err = readProcessFile(dir, "status"); err != nil {
			return processView{}, err
		}
	}

	if _, again, err := readProcessStat(dir); err != nil || again != start {
		return processView{}, errProcessGone
	}
	return view, nil
}

func classifyProcess(record ProcessRecord) ResourceState {
	if !record.valid() {
		return ResourcesUnknown
	}
	_, err := inspectProcess(record.Process)
	switch {
	case err == nil:
		return ResourcesPresent
	case errors.Is(err, errProcessGone):
		return ResourcesAbsent
	default:
		return ResourcesUnknown
	}
}

func inspectProcessRecord(record ProcessRecord) Observation {
	return Observation{Owner: record.Owner, State: classifyProcess(record)}
}

func verifyProcess(record ProcessRecord, uid, gid uint32) (bool, error) {
	if !record.valid() {
		return false, ErrChildIdentity
	}
	view, err := inspectProcess(record.Process)
	if err != nil || view.state == zombieState {
		return false, ErrChildIdentity
	}
	if view.executable != record.Executable {
		return false, nil
	}
	if procstatus.CheckWorkerIdentity(view.status, uid, gid) != nil {
		return true, ErrChildIdentity
	}
	return true, nil
}

func awaitProcess(ctx context.Context, record ProcessRecord, uid, gid uint32) error {
	deadline := time.NewTimer(execVerifyTimeout)
	defer deadline.Stop()
	poll := time.NewTicker(execPollInterval)
	defer poll.Stop()

	for {
		executed, err := verifyProcess(record, uid, gid)
		if err != nil {
			return ErrChildIdentity
		}
		if executed {
			return nil
		}

		select {
		case <-ctx.Done():
			return ErrChildIdentity
		case <-deadline.C:
			return ErrChildIdentity
		case <-poll.C:
		}
	}
}

func openProcessDir(pid int) (int, error) {
	if pid <= 0 {
		return -1, ErrProcessIdentity
	}
	fd, err := syscall.Open(filepath.Join(procRoot, strconv.Itoa(pid)), syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	return fd, processError(err)
}

func readProcessStat(dir int) (byte, uint64, error) {
	stat, err := readProcessFile(dir, "stat")
	if err != nil {
		return 0, 0, err
	}
	return parseProcessStat(stat)
}

func readProcessFile(dir int, name string) (string, error) {
	fd, err := syscall.Openat(dir, name, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", processError(err)
	}
	file := os.NewFile(uintptr(fd), name)
	defer file.Close()

	data, err := io.ReadAll(io.LimitReader(file, maxProcFileBytes+1))
	if err != nil {
		return "", processError(err)
	}
	if len(data) > maxProcFileBytes {
		return "", ErrProcessIdentity
	}
	return string(data), nil
}

func processExecutable(dir int) (FileIdentity, error) {
	fd, err := syscall.Openat(dir, "exe", syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return FileIdentity{}, processError(err)
	}
	defer syscall.Close(fd)

	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return FileIdentity{}, processError(err)
	}
	return FileIdentity{Device: uint64(stat.Dev), Inode: stat.Ino}, nil
}

func processError(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ESRCH):
		return errProcessGone
	default:
		return ErrProcessIdentity
	}
}
