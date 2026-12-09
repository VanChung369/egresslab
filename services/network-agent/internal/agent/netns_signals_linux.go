package agent

import (
	"os/exec"
	"syscall"
	"time"
)

// commandWaitDelay bounds Wait once a command is killed or has exited: a process it left in its own
// group, which its kill does not reach, may still hold its output open.
const commandWaitDelay = time.Second

func isolateFromTerminalSignals(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = commandWaitDelay
}
