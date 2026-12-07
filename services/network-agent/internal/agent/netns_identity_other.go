//go:build !linux

package agent

import "context"

type kernelNetNSIdentity struct{}

func newKernelNetNSIdentity(string) (kernelNetNSIdentity, error) {
	return kernelNetNSIdentity{}, ErrLinuxRequired
}

func lockNamespaceDirectory(context.Context, string) (func(), error) {
	return nil, ErrLinuxRequired
}

func (kernelNetNSIdentity) create(context.Context, string, func(netnsIdentity) error) (netnsIdentity, error) {
	return netnsIdentity{}, ErrLinuxRequired
}

func (kernelNetNSIdentity) listLinks(context.Context, string, netnsIdentity) ([]byte, error) {
	return nil, ErrLinuxRequired
}

func (kernelNetNSIdentity) hasProcesses(context.Context, string, netnsIdentity) (bool, error) {
	return false, ErrLinuxRequired
}

func (kernelNetNSIdentity) abortClosingTCP(context.Context, string, netnsIdentity) error {
	return ErrLinuxRequired
}

func (kernelNetNSIdentity) runHopProbeNFT(context.Context, string, netnsIdentity, string, string, bool) error {
	return ErrLinuxRequired
}

func (kernelNetNSIdentity) identify(context.Context, string, bool) (netnsIdentity, error) {
	return netnsIdentity{}, ErrLinuxRequired
}

func (kernelNetNSIdentity) nsidHeld(int32) (bool, error) { return false, ErrLinuxRequired }
