package main

import (
	"syscall"
	"testing"
)

func TestOpenPathOnlyIsOPath(t *testing.T) {
	if openPathOnly != syscall.O_PATH {
		t.Fatalf("openPathOnly %#x, O_PATH %#x", openPathOnly, syscall.O_PATH)
	}
}
