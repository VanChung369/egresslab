package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
)

// recoveryReport grants nothing: an empty inventory is not proof enough to activate a runtime or
// release a reservation.
type recoveryReport struct {
	InventoryEmpty            bool                    `json:"inventory_empty"`
	Items                     []agent.LabRecoveryItem `json:"items"`
	RecoveryRequired          bool                    `json:"recovery_required"`
	ActivationAllowed         bool                    `json:"activation_allowed"`
	ReservationReleaseAllowed bool                    `json:"reservation_release_allowed"`
}

// scanJSON never cleans, and prints nothing when the scan fails.
func scanJSON(ctx context.Context, recovery labRecovery, requireEmpty bool, stdout io.Writer) error {
	items, err := recovery.Scan(ctx)
	if err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if items == nil {
		items = []agent.LabRecoveryItem{}
	}

	report := recoveryReport{InventoryEmpty: len(items) == 0, Items: items, RecoveryRequired: len(items) != 0}

	if err := json.NewEncoder(stdout).Encode(report); err != nil {
		return err
	}

	if requireEmpty && len(items) != 0 {
		return fmt.Errorf("runtime maintenance refused: %d managed resources remain", len(items))
	}

	return nil
}
