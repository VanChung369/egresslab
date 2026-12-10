//go:build !unix

package main

import "os"

func desktopInput() *os.File { return os.Stdin }
