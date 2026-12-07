//go:build linux

package main

import (
	"errors"

	"github.com/VanChung369/egresslab/services/network-agent/internal/helperipc"
)

func validateRouteValidationFlags(enabled bool, slots int, publicKeyFile string,
	lifecycle, vault, tunnel, singleProbe, multiProbe, proxy bool,
) error {
	if !enabled {
		return nil
	}
	if !helperipc.ValidConfiguredTunnelSlots(slots) || slots < 2 {
		return errors.New("route validation requires at least two configured tunnel slots")
	}
	if err := validateExperimentalTunnelSlots(slots, publicKeyFile, lifecycle, vault, tunnel, singleProbe, multiProbe, proxy); err != nil {
		return errors.New("route validation requires the complete authorized generation-bound runtime")
	}
	return nil
}
