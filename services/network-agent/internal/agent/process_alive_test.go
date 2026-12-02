package agent

import (
	"errors"
	"io/fs"
	"syscall"
	"testing"
)

func TestProcessAliveFailsClosed(t *testing.T) {
	for _, tt := range []struct {
		name    string
		current string
		err     error
		alive   bool
	}{
		{"same process", "100", nil, true},
		{"PID reused", "200", nil, false},
		{"gone", "", fs.ErrNotExist, false},
		{"exiting", "", syscall.ESRCH, false},
		{"unreadable", "", syscall.EACCES, true},
		{"too many files", "", syscall.EMFILE, true},
		{"malformed", "", errors.New("malformed /proc stat"), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			read := func(int) (string, error) { return tt.current, tt.err }

			if processAliveFrom(read, 42, "100") != tt.alive {
				t.Fatalf("alive should be %v", tt.alive)
			}
		})
	}
}
