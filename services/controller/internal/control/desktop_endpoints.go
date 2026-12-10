package control

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"time"
)

const EndpointCredentialRequestTimeout = 5 * time.Second

var errEndpointSigningKey = errors.New("the controller signing key is unavailable")

// DesktopEndpointHandler accepts credentials and edits ports over private controller IPC.
func DesktopEndpointHandler(store *Store, base http.Handler, openSigner func(context.Context, string) (LabSigner, error)) http.Handler {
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
		// The decoder's error can quote the request, credentials included.
		if err := requestJSON(r, &input); err != nil {
			fail(w, http.StatusBadRequest, CodeBadJSON, "invalid endpoint request")
			return
		}

		var prepare func(string) error
		noAuthentication := false
		if auth := input.Authentication; auth != nil {
			custom := auth.Mode == "custom"
			noAuthentication = auth.Mode == "none"
			valid := custom && validCustomCredentials(auth.EndpointCredentials) ||
				(auth.Mode == "random" || noAuthentication) && auth.EndpointCredentials == (EndpointCredentials{})
			if !valid {
				fail(w, http.StatusBadRequest, CodeValidation, "Invalid proxy authentication settings")
				return
			}
			if !noAuthentication {
				if openSigner == nil {
					fail(w, http.StatusServiceUnavailable, "KEYS_UNAVAILABLE", "The controller key is unavailable")
					return
				}
				dataDir := filepath.Dir(store.path)
				prepare = func(id string) error {
					ctx, cancel := context.WithTimeout(r.Context(), EndpointCredentialRequestTimeout)
					defer cancel()
					signer, err := openSigner(ctx, dataDir)
					if err != nil {
						return errEndpointSigningKey
					}
					var record string
					if custom {
						record, err = sealCustomEndpointCredentials(signer, id, auth.EndpointCredentials)
					} else {
						_, record, err = prepareEndpointCredentials(signer, id, nil)
					}
					if err != nil || ctx.Err() != nil {
						return errEndpointSigningKey
					}
					lock, err := lockEndpointCredentialsContext(ctx, dataDir, EndpointCredentialRequestTimeout)
					if err != nil {
						return errors.Join(errEndpointSigningKey, err)
					}
					defer lock.Close()
					dir := filepath.Join(dataDir, endpointCredentialDir)
					return writeEndpointCredentialRecord(dataDir, dir, filepath.Join(dir, id), record)
				}
			}
		}

		item, err := store.createEndpoint(input.Name, input.Protocol, input.ProfileID, input.Port, noAuthentication, prepare)
		if errors.Is(err, errEndpointSigningKey) {
			fail(w, http.StatusServiceUnavailable, "KEYS_UNAVAILABLE", "The controller key is unavailable")
			return
		}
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
