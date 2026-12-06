//go:build linux

package agent

import "testing"

// The production manager reads identities from the kernel; building it touches no namespace.
func TestNetNSLabManagerUsesKernelIdentity(t *testing.T) {
	m, err := NewNetNSLabManager()
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := m.identity.(kernelNetNSIdentity); !ok || m.retireWait <= 0 || m.ids == nil || m.retiring == nil {
		t.Fatalf("manager identity %T", m.identity)
	}
}
