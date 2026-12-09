package control

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// DevelopmentVersion is the version of a build nothing stamped: go run, go build and go test.
const DevelopmentVersion = "0.3.0-dev"

// Version is set by scripts/build-release.sh and the desktop sidecar build to the release version.
var Version = DevelopmentVersion

var viteDevOrigins = []string{"http://127.0.0.1:5173", "http://localhost:5173"}

type API struct {
	Store   *Store
	Started time.Time
	Agent   *AgentClient

	// Without ProfileDelete nothing is deleted.
	ProfileDelete func(ctx context.Context, profileID string) error
}

type ProfileRefusal struct{ Code, Message string }

func (e *ProfileRefusal) Error() string { return e.Message }

type apiError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

const (
	CodeBadJSON                  = "BAD_JSON"
	CodeValidation               = "VALIDATION_ERROR"
	CodeConflict                 = "CONFLICT"
	CodeNotFound                 = "NOT_FOUND"
	CodeInternalError            = "INTERNAL_ERROR"
	CodeStateUnsynced            = "STATE_UNSYNCED" // the change is in force, its directory sync failed
	CodeBadPage                  = "BAD_PAGE"
	CodeProfileDeleteUnavailable = "PROFILE_DELETE_UNAVAILABLE"
	CodeRouteNotVerified         = "ROUTE_NOT_VERIFIED"
	CodeHostBlocked              = "HOST_BLOCKED"
	CodeOriginBlocked            = "ORIGIN_BLOCKED"
	CodeIPCOperationDenied       = "IPC_OPERATION_DENIED"
	CodeIPCReplyTooLarge         = "IPC_REPLY_TOO_LARGE"
	CodeRuntimeStateUnavailable  = "RUNTIME_STATE_UNAVAILABLE"
)

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)

	if value != nil {
		_ = json.NewEncoder(w).Encode(value)
	}
}

func fail(w http.ResponseWriter, status int, code, message string) {
	respond(w, status, map[string]any{
		"error": apiError{Code: code, Message: message},
	})
}

const jsonMediaType = "application/json"

// JSONContentType: a request body is read only as the media type application/json, with any parameters.
func JSONContentType(r *http.Request) bool {
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && mediaType == jsonMediaType
}

func requestJSON(r *http.Request, into any) error {
	if !JSONContentType(r) {
		return fmt.Errorf("Content-Type must be application/json")
	}

	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 32768))
	defer clear(data)
	if err != nil {
		return err
	}

	reader := json.NewDecoder(bytes.NewReader(data))
	reader.DisallowUnknownFields()

	if err := reader.Decode(into); err != nil {
		return err
	}

	var extra any
	if err := reader.Decode(&extra); !errors.Is(err, io.EOF) {
		return fmt.Errorf("request body must contain exactly one JSON object")
	}

	return RejectRepeatedKeys(data)
}

func errorFor(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrValidation):
		fail(w, http.StatusBadRequest, CodeValidation, err.Error())

	case errors.Is(err, ErrConflict):
		fail(w, http.StatusConflict, CodeConflict, err.Error())

	case errors.Is(err, ErrNotFound):
		fail(w, http.StatusNotFound, CodeNotFound, err.Error())

	case errors.Is(err, ErrUnsynced):
		fail(w, http.StatusInternalServerError, CodeStateUnsynced, "The change was saved, but the disk did not confirm it")

	default:
		fail(w, http.StatusInternalServerError, CodeInternalError, "Could not save the requested change")
	}
}

const maxPageLimit = 500

// respondPage lists everything without a query, or one page for "limit" and "offset"; a page that
// is not the last names the next offset.
func respondPage[T any](w http.ResponseWriter, r *http.Request, items []T) {
	if r.URL.RawQuery == "" {
		respond(w, 200, map[string]any{"items": items})
		return
	}

	query, queryErr := url.ParseQuery(r.URL.RawQuery)
	limit, limitErr := strconv.Atoi(query.Get("limit"))
	offset, offsetErr := strconv.Atoi(query.Get("offset"))

	if queryErr != nil || len(query) != 2 || len(query["limit"]) != 1 || len(query["offset"]) != 1 || limitErr != nil ||
		offsetErr != nil || limit < 1 || limit > maxPageLimit || offset < 0 {
		fail(w, http.StatusBadRequest, CodeBadPage, fmt.Sprintf("Use limit (1-%d) and offset (0 or more)", maxPageLimit))
		return
	}

	start := min(offset, len(items))
	end := min(start+limit, len(items))

	page := map[string]any{"items": items[start:end]}
	if end < len(items) {
		page["next_offset"] = end
	}

	respond(w, 200, page)
}

func (a *API) Handler() http.Handler {
	return a.handler("")
}

// HTTPHandler is for the loopback HTTP process. Private desktop IPC uses Handler instead.
func (a *API) HTTPHandler(token string) http.Handler {
	if token == "" {
		return protectBrowserAccess(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fail(w, http.StatusServiceUnavailable, "CONTROL_TOKEN_REQUIRED", "The HTTP control token is not configured")
		}))
	}
	return a.handler(token)
}

func (a *API) handler(token string) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/health", func(w http.ResponseWriter, r *http.Request) {
		respond(w, 200, map[string]any{
			"status":         "ready",
			"version":        Version,
			"platform":       runtime.GOOS,
			"uptime_seconds": int(time.Since(a.Started).Seconds()),
			"mode":           "control-plane-only",
			"capabilities": map[string]bool{
				"proxy_runtime":       false,
				"vpn_runtime":         false,
				"routing_enforcement": false,
				"egress_verification": false,
			},
		})
	})

	mux.HandleFunc("GET /api/v1/overview", func(w http.ResponseWriter, r *http.Request) {
		profiles, endpoints := a.Store.Snapshot()
		respond(w, 200, map[string]any{
			"profiles":                  len(profiles),
			"proxy_endpoints":           len(endpoints),
			"active_proxies":            0,
			"connected_vpns":            0,
			"verified_exit_ips":         0,
			"network_enforcement_ready": false,
		})
	})

	mux.HandleFunc("GET /api/v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		respondPage(w, r, a.Store.Profiles())
	})

	mux.HandleFunc("POST /api/v1/profiles", func(w http.ResponseWriter, r *http.Request) {
		var input profileSettings
		if err := requestJSON(r, &input); err != nil {
			fail(w, 400, CodeBadJSON, err.Error())
			return
		}

		item, err := a.Store.createProfile(input)
		if err != nil {
			errorFor(w, err)
			return
		}

		respond(w, 201, item)
	})

	mux.HandleFunc("DELETE /api/v1/profiles/{id}", func(w http.ResponseWriter, r *http.Request) {
		if a.ProfileDelete == nil {
			fail(w, http.StatusConflict, CodeProfileDeleteUnavailable, "Profile deletion needs the runtime and reservation checks")
			return
		}

		var refusal *ProfileRefusal

		if err := a.ProfileDelete(r.Context(), r.PathValue("id")); errors.As(err, &refusal) {
			fail(w, http.StatusConflict, refusal.Code, refusal.Message)
			return
		} else if err != nil {
			errorFor(w, err)
			return
		}

		w.WriteHeader(204)
	})

	mux.HandleFunc("GET /api/v1/endpoints", func(w http.ResponseWriter, r *http.Request) {
		respondPage(w, r, a.Store.Endpoints())
	})

	mux.HandleFunc("POST /api/v1/endpoints", func(w http.ResponseWriter, r *http.Request) {
		var input struct {
			Name      string `json:"name"`
			Protocol  string `json:"protocol"`
			ProfileID string `json:"profile_id"`
			Port      int    `json:"port"`
		}
		if err := requestJSON(r, &input); err != nil {
			fail(w, 400, CodeBadJSON, err.Error())
			return
		}

		item, err := a.Store.CreateEndpoint(input.Name, input.Protocol, input.ProfileID, input.Port)
		if err != nil {
			errorFor(w, err)
			return
		}

		respond(w, 201, item)
	})

	mux.HandleFunc("DELETE /api/v1/endpoints/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := a.Store.DeleteEndpoint(r.PathValue("id")); err != nil {
			errorFor(w, err)
			return
		}

		w.WriteHeader(204)
	})

	mux.HandleFunc("POST /api/v1/endpoints/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		fail(
			w,
			409,
			CodeRouteNotVerified,
			"Proxy activation is disabled until VPN isolation, egress IP verification, and the kill-switch are enforced",
		)
	})

	// Managed tunnels do not exist yet; this lists WireGuard interfaces the agent discovered,
	// each marked managed=false.
	mux.HandleFunc("GET /api/v1/tunnels", func(w http.ResponseWriter, r *http.Request) {
		if a.Agent == nil {
			respond(w, 200, map[string]any{"items": []DiscoveredTunnel{}})
			return
		}

		respond(w, 200, map[string]any{"items": discoveredTunnels(a.Agent.Snapshot(r.Context()))})
	})

	// Agents and tunnels from one snapshot, so a client needs only one round of agent calls.
	mux.HandleFunc("GET /api/v1/discovery", func(w http.ResponseWriter, r *http.Request) {
		if a.Agent == nil {
			respond(w, 200, map[string]any{"agents": []AgentStatus{}, "tunnels": []DiscoveredTunnel{}})
			return
		}

		snapshot := a.Agent.Snapshot(r.Context())
		respond(w, 200, map[string]any{"agents": []AgentStatus{snapshot}, "tunnels": discoveredTunnels(snapshot)})
	})

	mux.HandleFunc("GET /api/v1/agents", func(w http.ResponseWriter, r *http.Request) {
		if a.Agent == nil {
			respond(w, 200, map[string]any{"items": []AgentStatus{}})
			return
		}

		respond(w, 200, map[string]any{
			"items": []AgentStatus{a.Agent.Snapshot(r.Context())},
		})
	})

	var handler http.Handler = mux
	if token != "" {
		expected := []byte("Bearer " + token)
		handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), expected) != 1 {
				w.Header().Set("WWW-Authenticate", "Bearer")
				fail(w, http.StatusUnauthorized, "CONTROL_UNAUTHORIZED", "The HTTP control token is invalid or missing")
				return
			}
			mux.ServeHTTP(w, r)
		})
	}
	return protectBrowserAccess(handler)
}

func protectBrowserAccess(next http.Handler) http.Handler {
	// Browser origins allowed to use the loopback HTTP development server; the Vite dev server's only
	// in a build nothing stamped.
	allowed := map[string]bool{
		"tauri://localhost":       true,
		"http://tauri.localhost":  true,
		"https://tauri.localhost": true,
	}
	if Version == DevelopmentVersion {
		for _, origin := range viteDevOrigins {
			allowed[origin] = true
		}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Block DNS rebinding: an attacker page that resolves its own domain to
		// 127.0.0.1 makes same-origin GETs, which carry no Origin header for the
		// check below to catch. The browser still sends the attacker's hostname.
		if !isLoopbackHost(r.Host) {
			fail(w, 403, CodeHostBlocked, "Host not allowed")
			return
		}

		origin := r.Header.Get("Origin")
		if origin != "" {
			if !allowed[origin] {
				fail(w, 403, CodeOriginBlocked, "Browser origin not allowed")
				return
			}

			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type")
		}

		w.Header().Set("X-Content-Type-Options", "nosniff")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}

func isLoopbackHost(hostport string) bool {
	host, _, err := net.SplitHostPort(hostport)
	if err != nil {
		host = hostport
	}

	host = strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if strings.EqualFold(host, "localhost") {
		return true
	}

	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
