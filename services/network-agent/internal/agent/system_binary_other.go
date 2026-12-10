//go:build !unix

package agent

import "errors"

func trustedSystemFile(string, uint32) error { return errors.New("system executables need Unix") }
