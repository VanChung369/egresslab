//go:build !windows

package labruntime

import (
	"context"
	"errors"
)

func newWSL(string) (launcher, error) {
	return nil, errors.New("the WSL runtime requires Windows")
}

func listWSL(context.Context) ([]Target, error) {
	return nil, errors.New("the WSL runtime requires Windows")
}
