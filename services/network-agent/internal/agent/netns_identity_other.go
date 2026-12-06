//go:build !linux

package agent

import "context"

type kernelNetNSIdentity struct {
	run netNSCommand
}

func (kernelNetNSIdentity) mark(context.Context, string) (string, error) { return "", ErrLinuxRequired }

func (kernelNetNSIdentity) identify(context.Context, string, bool) (netnsIdentity, error) {
	return netnsIdentity{}, ErrLinuxRequired
}

func (kernelNetNSIdentity) nsidHeld(int32) (bool, error) { return false, ErrLinuxRequired }
