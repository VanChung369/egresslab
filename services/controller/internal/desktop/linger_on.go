//go:build acceptancelinger

package desktop

import (
	"log"
	"os"
	"strings"
	"time"
)

// Acceptance builds only (-tags acceptancelinger), to run a stop past a slow listener on a real
// runtime: EGRESSLAB_ACCEPTANCE_LINGER=<endpoint_id>=<duration> keeps that endpoint's listener, and
// its serving lock, from ending for the duration after its clients end.
func lingerAfterClients(endpointID string) {
	id, raw, ok := strings.Cut(os.Getenv("EGRESSLAB_ACCEPTANCE_LINGER"), "=")
	if !ok || id != endpointID {
		return
	}

	wait, err := time.ParseDuration(raw)
	if err != nil || wait <= 0 {
		return
	}

	log.Printf("endpoint %s: acceptance build lingers %s before its listener ends", endpointID, wait)
	time.Sleep(wait)
}
