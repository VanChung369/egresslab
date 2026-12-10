package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/VanChung369/egresslab/services/network-agent/internal/agent"
)

const (
	listenAddress     = "127.0.0.1:8788"
	readHeaderTimeout = 5 * time.Second
	readTimeout       = 10 * time.Second
	writeTimeout      = 10 * time.Second
	idleTimeout       = 60 * time.Second
	// install-runtime.py writes it before removing any binary and removes it last.
	uninstallMarker = "/var/lib/egresslab/uninstall.pending"
)

func main() {
	// The HTTP API is read-only; refuse to serve it with root or networking capabilities.
	if err := agent.RequireUnprivilegedAgent(); err != nil {
		log.Fatal(err)
	}
	if err := requireNoUninstall(uninstallMarker); err != nil {
		log.Fatal(err)
	}

	token := os.Getenv("EGRESSLAB_AGENT_TOKEN")
	handler, err := agent.NewAuthenticatedHTTPHandler(token)
	if err != nil {
		log.Fatal("network agent configuration: ", err)
	}

	log.Println("EgressLab Network Agent listening on " + listenAddress)

	log.Fatal(newServer(handler).ListenAndServe())
}

// A marker the agent cannot look for counts as present: the installer keeps its directory searchable.
func requireNoUninstall(marker string) error {
	_, err := os.Lstat(marker)
	switch {
	case err == nil:
		return errors.New("runtime uninstall is incomplete; resume uninstall")
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("cannot verify runtime maintenance state: %w", err)
	}
	return err
}

func newServer(handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              listenAddress,
		Handler:           handler,
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
	}
}
