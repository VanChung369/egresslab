//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

type vaultCheckReport struct {
	Compatible   bool `json:"compatible"`
	VaultOpened  bool `json:"vault_opened"`
	NetworkReady bool `json:"network_ready"`
}

// check opens the vault as the helper would and writes nothing: the key, the data file and every
// stage stay as they are. A helper with -enable-vault holds the vault lock, so it is refused then.
func (l vaultLayout) check(stdout io.Writer) error {
	vault, err := l.open()
	if err != nil {
		return fmt.Errorf("managed vault compatibility check failed: %w", err)
	}
	defer vault.Close()

	pending, err := l.fileExists(l.importPath())
	if err != nil {
		return fmt.Errorf("unsafe pending vault import: %w", err)
	}
	if pending {
		return errors.New("finish or review the pending vault import first")
	}

	return json.NewEncoder(stdout).Encode(vaultCheckReport{Compatible: true, VaultOpened: true})
}
