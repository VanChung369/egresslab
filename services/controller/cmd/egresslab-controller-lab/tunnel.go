package main

import (
	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func (s *session) stageInfo(profileID string) (control.LabStageInfo, error) {
	return s.ops().StageInfo(profileID)
}

func (s *session) connectTunnel(profileID, namespace, stageID string) (control.LabInfo, error) {
	return s.ops().ConnectTunnel(profileID, namespace, stageID)
}
