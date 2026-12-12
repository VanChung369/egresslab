//go:build linux

package transport

import (
	"context"
	"errors"
	"syscall"
	"time"
)

// pidfd_send_signal(2): 424 in the amd64 table and in the generic one arm64 uses.
const sysPidfdSendSignal = 424

// stopRecorded ends a process this helper did not start. It signals through the /proc descriptor that
// identifies the process, so a reused PID is never hit, and takes only that descriptor failing as
// proof of exit.
func stopRecorded(ctx context.Context, record ProcessRecord, grace time.Duration) error {
	dir, _, err := locateProcess(record.Process)
	if errors.Is(err, errProcessGone) {
		return nil
	}
	if err != nil {
		return ErrChildStopUnconfirmed
	}
	defer syscall.Close(dir)
	if signalProcess(dir, syscall.SIGTERM) != nil {
		return ErrChildStopUnconfirmed
	}
	graceCtx, cancel := context.WithTimeout(ctx, grace)
	err = awaitGone(graceCtx, dir, record.Process.StartTime)
	cancel()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) || signalProcess(dir, syscall.SIGKILL) != nil {
		return ErrChildStopUnconfirmed
	}
	if awaitGone(ctx, dir, record.Process.StartTime) != nil {
		return ErrChildStopUnconfirmed
	}
	return nil
}

// signalProcess takes ESRCH, a process already exited, as delivered: awaitGone decides.
func signalProcess(dir int, sig syscall.Signal) error {
	_, _, errno := syscall.Syscall6(sysPidfdSendSignal, uintptr(dir), uintptr(sig), 0, 0, 0, 0)
	if errno != 0 && errno != syscall.ESRCH {
		return errno
	}
	return nil
}

// awaitGone waits until the descriptor proves the process reaped; a zombie is still there.
func awaitGone(ctx context.Context, dir int, start uint64) error {
	poll := time.NewTicker(execPollInterval)
	defer poll.Stop()
	for {
		err := confirmProcess(dir, start)
		if errors.Is(err, errProcessGone) {
			return nil
		}
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
}
