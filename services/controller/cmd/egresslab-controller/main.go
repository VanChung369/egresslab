package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/desktop"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/secretenv"
)

func main() {
	address := flag.String("listen", "127.0.0.1:8787", "Loopback HTTP control API address")
	desktopIPC := flag.Bool("desktop", false, "Serve private desktop IPC over stdin/stdout")
	flag.Parse()

	host, port, err := net.SplitHostPort(*address)
	if err != nil || (host != "127.0.0.1" && host != "localhost" && host != "::1") {
		log.Fatal("control API must listen on loopback only")
	}
	if host == "localhost" {
		*address = net.JoinHostPort("127.0.0.1", port)
	}
	controlToken := os.Getenv(secretenv.ControlToken)
	if !*desktopIPC {
		if err := control.CheckControlToken(controlToken); err != nil {
			log.Fatal(err)
		}
	}

	root := os.Getenv("EGRESSLAB_DATA_DIR")
	if root == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			log.Fatal(err)
		}

		root = filepath.Join(config, "EgressLab")
	}

	// A reservation commit checks runtimes.json by absolute path.
	root, err = filepath.Abs(root)
	if err != nil {
		log.Fatal(err)
	}

	storeLock, err := control.LockControllerStore(root)
	if errors.Is(err, control.ErrControllerRunning) {
		log.Print("Controller store unavailable: ", err)
		os.Exit(control.ExitControllerRunning)
	}

	if err != nil {
		log.Fatal("Controller store unavailable: ", err)
	}
	defer storeLock.Close()

	store, err := control.NewStore(filepath.Join(root, "state.json"))
	if err != nil {
		log.Fatal(err)
	}

	var agent *control.AgentClient
	if token := os.Getenv(secretenv.AgentToken); token != "" {
		agent, err = control.NewAgentClient(token)
		if err != nil {
			log.Fatal("agent client configuration: ", err)
		}
	}

	deps := labops.Deps{
		OpenKeys:        keystore.Open,
		Now:             time.Now,
		ReservationRoot: labops.DefaultReservationRoot,
	}
	api := &control.API{
		Store:         store,
		Started:       time.Now(),
		Agent:         agent,
		ProfileDelete: labops.ProfileDeleter(deps, root, store.DeleteProfile),
	}

	if *desktopIPC {
		profiles := control.DesktopProfileHandler(store, control.DesktopRuntimeHandler(root, api.Handler()),
			labops.ProfileConfigurationGuard(deps, root))
		handler, shutdown := desktop.Start(context.Background(), root, store, profiles)

		err := control.ServeDesktopIPCWithShutdown(desktopInput(), os.Stdout, handler, func() {
			ctx, cancel := context.WithTimeout(context.Background(), 800*time.Millisecond)
			defer cancel()
			if stopErr := shutdown(ctx); stopErr != nil {
				log.Print("Desktop shutdown: ", stopErr)
			}
		})
		if err != nil {
			log.Fatal("Desktop IPC: ", err)
		}

		return
	}

	server := &http.Server{
		Addr:              *address,
		Handler:           api.HTTPHandler(controlToken),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	log.Printf("EgressLab controller %s listening at http://%s", control.Version, *address)
	log.Printf("Mode: control-plane-only (no live VPN or proxy routing)")
	log.Fatal(server.ListenAndServe())
}
