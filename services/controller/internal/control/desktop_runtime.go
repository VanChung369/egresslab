package control

import "net/http"

type DesktopRuntimeConfig struct {
	Runtimes []TrustedRuntime `json:"runtimes"`
	Bindings []RuntimeBinding `json:"bindings"`
}

func DesktopRuntimeHandler(dataDir string, base http.Handler) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/runtime-config", func(w http.ResponseWriter, r *http.Request) {
		state, err := LoadRuntimeState(dataDir)
		if err != nil {
			fail(w, http.StatusServiceUnavailable, "RUNTIME_STATE_UNAVAILABLE", "Could not read runtime configuration")
			return
		}

		respond(w, http.StatusOK, DesktopRuntimeConfig{Runtimes: state.Runtimes, Bindings: state.Bindings})
	})

	mux.Handle("/", base)

	return mux
}
