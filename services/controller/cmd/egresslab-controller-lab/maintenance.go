package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
)

func (s *session) withRuntimeMaintenance(runtimeID string, command []string) error {
	authority, _, err := s.openReservationAuthority()
	if err != nil {
		return reservationCommandError(err)
	}
	info := authority.Info()
	snapshot := map[string]any{
		"runtime_id":   runtimeID,
		"reservations": []any{},
		"authority": map[string]string{
			"id": info.ID, "public_key_sha256": info.PublicKeySHA256,
		},
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}

	return authority.WithRuntimeMaintenance(runtimeID, func() error {
		child := exec.Command(command[0], command[1:]...)
		child.Stdin = bytes.NewReader(data)
		child.Stdout = s.d.stdout
		child.Stderr = os.Stderr
		return child.Run()
	})
}
