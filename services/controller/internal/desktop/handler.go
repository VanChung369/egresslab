package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/control"
	"github.com/VanChung369/egresslab/services/controller/internal/keystore"
	"github.com/VanChung369/egresslab/services/controller/internal/labops"
	"github.com/VanChung369/egresslab/services/controller/internal/labruntime"
)

// Start wires the desktop controller's routes in front of base, starts the runtime observer, and
// marks interrupted operations. Only the -desktop controller calls it; the HTTP API has none of this.
func Start(ctx context.Context, dataDir string, base http.Handler) http.Handler {
	gate := &sync.Mutex{}

	observer := newRuntimeObserver(dataDir, gate, time.Now)

	engine := newLabEngine(dataDir, labops.Deps{
		OpenKeys:        keystore.Open,
		Now:             time.Now,
		ReservationRoot: labops.DefaultReservationRoot,
	})

	manager := NewManager(dataDir, engine, gate, time.Now, observer.Refresh)
	observer.after = manager.RefreshRoutes

	go observer.run(ctx)

	return newHandler(manager, observer, base)
}

func newHandler(manager *Manager, observer *runtimeObserver, base http.Handler) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/v1/runtime-status", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, observer.Snapshot())
	})

	mux.HandleFunc("GET /api/v1/managed-tunnels", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, manager.Snapshot().Tunnels())
	})

	mux.HandleFunc("GET /api/v1/reservations", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, manager.Snapshot().ReservedIPs())
	})

	mux.HandleFunc("GET /api/v1/lease-status", func(w http.ResponseWriter, r *http.Request) {
		respond(w, http.StatusOK, manager.Snapshot().Leases())
	})

	mux.HandleFunc("GET /api/v1/operations", func(w http.ResponseWriter, r *http.Request) {
		ops, err := manager.Operations()
		if err != nil {
			fail(w, err)
			return
		}

		respond(w, http.StatusOK, map[string]any{"items": ops})
	})

	mux.HandleFunc("GET /api/v1/operations/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !control.ValidDesktopOperationID(id) {
			fail(w, labruntime.Errorf(CodeOperationUnknown, "operation not found"))
			return
		}

		op, ok, err := manager.Operation(id)
		switch {
		case err != nil:
			fail(w, err)
		case !ok:
			fail(w, labruntime.Errorf(CodeOperationUnknown, "operation not found"))
		default:
			respond(w, http.StatusOK, op)
		}
	})

	mux.HandleFunc("POST /api/v1/operations", func(w http.ResponseWriter, r *http.Request) {
		request, err := decodeRequest(r)
		if err != nil {
			fail(w, errInvalidRequest)
			return
		}

		op, err := manager.Submit(request)
		if err != nil {
			fail(w, err)
			return
		}

		respond(w, http.StatusAccepted, op)
	})

	mux.Handle("/", base)

	return mux
}

func decodeRequest(r *http.Request) (OperationRequest, error) {
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
		return OperationRequest{}, errInvalidRequest
	}

	data, err := io.ReadAll(http.MaxBytesReader(nil, r.Body, 4096))
	if err != nil {
		return OperationRequest{}, err
	}

	var request OperationRequest

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&request); err != nil {
		return OperationRequest{}, err
	}

	if err := decoder.Decode(&json.RawMessage{}); !errors.Is(err, io.EOF) {
		return OperationRequest{}, errInvalidRequest
	}

	return request, nil
}

func respond(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

// fail answers with the error's code; its message stays in the controller's log.
func fail(w http.ResponseWriter, err error) {
	code := labruntime.ErrorCode(err)

	status := http.StatusConflict

	switch code {
	case CodeInvalidRequest:
		status = http.StatusBadRequest
	case CodeOperationUnknown, CodeProfileNotFound:
		status = http.StatusNotFound
	case CodeOperationStore, labruntime.CodeInternal:
		status = http.StatusServiceUnavailable
	}

	respond(w, status, map[string]any{"error": map[string]string{"code": code, "message": message(code)}})
}

func message(code string) string {
	switch code {
	case CodeInvalidRequest:
		return "Invalid operation request"
	case CodeOperationActive:
		return "Another operation is queued or running"
	case CodeOperationStore:
		return "Operations are unavailable: their record could not be read or written"
	case CodeOperationUnknown:
		return "Operation not found"
	case CodeProfileNotFound:
		return "Profile not found"
	case CodeProfileNotBound:
		return "Profile has no runtime binding"
	case labruntime.CodeRuntimeUntrusted:
		return "Runtime is not trusted"
	default:
		return "Operation refused"
	}
}
