//go:build linux

package transport

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

var (
	ErrChildStart           = errors.New("transport child start failed")
	ErrChildStopUnconfirmed = errors.New("transport child exit unconfirmed")
)

const childStopGrace = 2 * time.Second

type child struct {
	process  *os.Process
	identity ProcessIdentity
	done     chan struct{}
	grace    time.Duration
}

func startChild(ctx context.Context, command childCommand) (*child, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	cmd := command.cmd
	if cmd == nil || !filepath.IsAbs(cmd.Path) || cmd.Env == nil || cmd.Process != nil || cmd.Cancel != nil ||
		cmd.Stdin != nil || cmd.Stdout != nil || cmd.Stderr != nil || len(cmd.ExtraFiles) != 0 {
		return nil, ErrChildStart
	}

	if err := cmd.Start(); err != nil {
		return nil, ErrChildStart
	}

	identity, err := captureProcess(cmd.Process.Pid)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, ErrChildStart
	}

	c := &child{process: cmd.Process, identity: identity, done: make(chan struct{}), grace: childStopGrace}
	go func() {
		defer close(c.done)
		_ = cmd.Wait()
	}()
	return c, nil
}

func (c *child) record(owner Owner, target Executable) ProcessRecord {
	return ProcessRecord{Owner: owner, Process: c.identity, Executable: target.identity}
}

func (c *child) exited() bool {
	select {
	case <-c.done:
		return true
	default:
		return false
	}
}

func (c *child) stop(ctx context.Context) error {
	if c.exited() {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return errors.Join(ErrChildStopUnconfirmed, err)
	}

	if err := c.process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) && !c.exited() {
		return ErrChildStopUnconfirmed
	}

	timer := time.NewTimer(c.grace)
	defer timer.Stop()

	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ErrChildStopUnconfirmed
	case <-timer.C:
	}

	if err := c.process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) && !c.exited() {
		return ErrChildStopUnconfirmed
	}

	select {
	case <-c.done:
		return nil
	case <-ctx.Done():
		return ErrChildStopUnconfirmed
	}
}
