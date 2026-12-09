//go:build !windows

package agent

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A FIFO swapped in between a reader's Lstat and its open must not hang the open; the reader's own check
// of the open file then refuses it.
func TestOpenForReadDoesNotBlockOnAFIFO(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "swapped")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)

	go func() {
		file, err := openForRead(fifo)
		if err == nil {
			file.Close()
		}
		done <- err
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		if writer, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			writer.Close()
		}
		<-done
		t.Fatal("opening a FIFO blocked")
	}
}
