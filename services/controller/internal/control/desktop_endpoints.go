package control

import (
	"errors"
	"net/http"
)

// DesktopEndpointHandler edits a stopped listener's port over private controller IPC.
func DesktopEndpointHandler(store *Store, base http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("PATCH /api/v1/endpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Port int `json:"port"`
		}
		if err := requestJSON(r, &input); err != nil {
			fail(w, http.StatusBadRequest, CodeBadJSON, err.Error())
			return
		}
		item, err := store.UpdateEndpointPort(r.PathValue("id"), input.Port)
		if errors.Is(err, ErrEndpointServed) {
			fail(w, http.StatusConflict, "ENDPOINT_ACTIVE", err.Error())
			return
		}
		if err != nil {
			errorFor(w, err)
			return
		}
		respond(w, http.StatusOK, item)
	})
	mux.Handle("/", base)
	return mux
}
