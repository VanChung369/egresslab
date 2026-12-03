package main

import (
	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func (s *session) probeEgressMulti(profileID, namespace string) (control.LabMultiProbeInfo, error) {
	return s.ops().ProbeEgressMulti(profileID, namespace)
}
