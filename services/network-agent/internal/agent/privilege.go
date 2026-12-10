package agent

import (
	"fmt"
	"os"
	"runtime"

	"github.com/VanChung369/egresslab/services/network-agent/internal/procstatus"
)

// The HTTP-facing agent must never hold the privileges that ip/wg/nft changes need
// (docs/PRIVILEGED-HELPER.md).
var ErrPrivilegedAgent = procstatus.ErrPrivileged

// RequireUnprivilegedAgent fails closed if the process status cannot be read on Linux.
func RequireUnprivilegedAgent() error {
	if runtime.GOOS != "linux" {
		return nil
	}

	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("%w: cannot read process status: %v", ErrPrivilegedAgent, err)
	}

	return procstatus.CheckAgent(string(status))
}
