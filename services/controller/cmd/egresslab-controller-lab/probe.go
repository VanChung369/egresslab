package main

import (
	"github.com/VanChung369/egresslab/services/controller/internal/control"
)

func (s *session) probeEgress(profileID, namespace string) (control.LabProbeInfo, error) {
	return s.ops().ProbeEgress(profileID, namespace)
}
