//go:build !linux

package dialtrace

import "time"

var processStart = time.Now()

// Now is monotonic within this process only; the dial worker it would be compared with runs on
// Linux alone.
func Now() int64 {
	return int64(time.Since(processStart)) + 1
}
