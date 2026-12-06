package control

import (
	"context"
	"errors"
	"net/http"
)

// DesktopProfileHandler edits profiles over private desktop IPC.
func DesktopProfileHandler(store *Store, base http.Handler, guard func(context.Context, string, func() error) error) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("PATCH /api/v1/profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		var input profileSettings
		if err := requestJSON(r, &input); err != nil {
			fail(w, 400, CodeBadJSON, err.Error())
			return
		}

		id := r.PathValue("id")
		var item RoutingProfile
		change := func() error {
			var err error
			item, err = store.configureProfile(id, input)
			return err
		}
		var err error
		if input.Route != (RouteDefinition{}) || input.PreferredRuntimeID != nil {
			if guard == nil {
				fail(w, http.StatusConflict, CodeConflict, "Profile routing changes need runtime and reservation checks")
				return
			}
			err = guard(r.Context(), id, change)
		} else {
			err = change()
		}
		var refusal *ProfileRefusal
		if errors.As(err, &refusal) {
			fail(w, http.StatusConflict, refusal.Code, refusal.Message)
			return
		}
		if err != nil {
			errorFor(w, err)
			return
		}

		respond(w, 200, item)
	})

	mux.Handle("/", base)

	return mux
}
