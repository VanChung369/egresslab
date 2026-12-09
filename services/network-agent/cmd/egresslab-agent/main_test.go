package main

import (
	"net/http"
	"testing"
)

// A slow client can hold a connection open in no phase of a request.
func TestNewServerBoundsEveryPhase(t *testing.T) {
	server := newServer(http.NotFoundHandler())

	if server.ReadHeaderTimeout <= 0 || server.ReadTimeout <= 0 || server.WriteTimeout <= 0 || server.IdleTimeout <= 0 {
		t.Fatalf("unbounded server: header %s, read %s, write %s, idle %s",
			server.ReadHeaderTimeout, server.ReadTimeout, server.WriteTimeout, server.IdleTimeout)
	}
}
