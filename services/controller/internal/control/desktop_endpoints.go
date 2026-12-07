package control

import (
	"errors"
	"net/http"
	"path/filepath"
)

// DesktopEndpointHandler accepts credentials and edits ports over private controller IPC.
func DesktopEndpointHandler(store *Store, base http.Handler, openSigner func(string) (LabSigner, error)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/endpoints", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Name           string `json:"name"`
			Protocol       string `json:"protocol"`
			ProfileID      string `json:"profile_id"`
			Port           int    `json:"port"`
			Authentication *struct {
				Mode string `json:"mode"`
				EndpointCredentials
			} `json:"authentication"`
		}
		if err := requestJSON(r, &input); err != nil {
			fail(w, http.StatusBadRequest, CodeBadJSON, err.Error())
			return
		}

		var prepare func(string) error
		if auth := input.Authentication; auth != nil {
			custom := auth.Mode == "custom"
			if custom && !validCustomCredentials(auth.EndpointCredentials) ||
				!custom && (auth.Mode != "random" || auth.EndpointCredentials != (EndpointCredentials{})) {
				fail(w, http.StatusBadRequest, CodeValidation, "Invalid proxy authentication settings")
				return
			}
			if openSigner == nil {
				fail(w, http.StatusServiceUnavailable, "KEYS_UNAVAILABLE", "The controller key is unavailable")
				return
			}
			dataDir := filepath.Dir(store.path)
			prepare = func(id string) error {
				signer, err := openSigner(dataDir)
				if err != nil {
					return err
				}
				if custom {
					return writeCustomEndpointCredentials(dataDir, signer, id, auth.EndpointCredentials)
				}
				_, err = endpointNonceCredentials(dataDir, signer, id, false)
				return err
			}
		}

		item, err := store.createEndpoint(input.Name, input.Protocol, input.ProfileID, input.Port, prepare)
		if err != nil {
			errorFor(w, err)
			return
		}
		respond(w, http.StatusCreated, item)
	})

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
