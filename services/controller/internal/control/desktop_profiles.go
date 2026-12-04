package control

import "net/http"

// DesktopProfileHandler adds the desktop's profile rename in front of base. The HTTP API has none.
func DesktopProfileHandler(store *Store, base http.Handler) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("PATCH /api/v1/profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Name string `json:"name"`
		}
		if err := requestJSON(r, &input); err != nil {
			fail(w, 400, CodeBadJSON, err.Error())
			return
		}

		item, err := store.RenameProfile(r.PathValue("id"), input.Name)
		if err != nil {
			errorFor(w, err)
			return
		}

		respond(w, 200, item)
	})

	mux.Handle("/", base)

	return mux
}
