package control

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	desktopIPCVersion = 1
	maxDesktopRequest = 32 * 1024
	maxDesktopReply   = 1024 * 1024
)

var ErrControllerRunning = errors.New("another EgressLab controller is using this data directory")

// ExitControllerRunning is the controller's exit status when ErrControllerRunning stops it.
const ExitControllerRunning = 3

// desktopPageQuery is the only query desktop IPC passes on: a page of a list.
var (
	desktopPageQuery   = regexp.MustCompile(`^limit=[1-9][0-9]{0,2}&offset=(0|[1-9][0-9]{0,6})$`)
	desktopRangeQuery  = regexp.MustCompile(`^range=(live|hour|day)$`)
	desktopEventsQuery = regexp.MustCompile(`^after=(0|[1-9][0-9]{0,18})$`)
)

var desktopOperationIDPattern = regexp.MustCompile(`^op_[0-9a-f]{32}$`)

func ValidDesktopOperationID(id string) bool { return desktopOperationIDPattern.MatchString(id) }

type DesktopRequest struct {
	Version int             `json:"version"`
	Method  string          `json:"method"`
	Path    string          `json:"path"`
	Body    json.RawMessage `json:"body"`
}

type DesktopResponse struct {
	Version int             `json:"version"`
	Status  int             `json:"status"`
	Body    json.RawMessage `json:"body"`
}

// LockControllerStore admits one writer of root's Store, HTTP or desktop. The lock is released
// when the file is closed or the process exits; the file itself stays.
func LockControllerStore(root string) (*os.File, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}

	file, err := lockNamedFile(filepath.Join(root, "controller-writer.lock"))
	if errors.Is(err, ErrReservationBusy) {
		return nil, ErrControllerRunning
	}

	return file, err
}

func desktopRouteAllowed(method, path string) bool {
	switch method {
	case http.MethodGet:
		if list, query, ok := strings.Cut(path, "?"); ok {
			switch list {
			case "/profiles", "/endpoints":
				return desktopPageQuery.MatchString(query)
			case "/metrics/history":
				return desktopRangeQuery.MatchString(query)
			case "/events":
				return desktopEventsQuery.MatchString(query)
			}

			return false
		}

		switch path {
		case "/health", "/overview", "/profiles", "/endpoints", "/agents", "/tunnels", "/discovery", "/runtime-config",
			"/runtime-status", "/runtime-targets", "/routes", "/endpoint-status", "/operations", "/recovery-policies",
			"/dashboard", "/topology", "/metrics", "/metrics/history", "/ip-status", "/events", "/diagnostics":
			return true
		}

		if id, ok := strings.CutPrefix(path, "/operations/"); ok {
			return ValidDesktopOperationID(id)
		}

		if rest, ok := strings.CutPrefix(path, "/endpoints/"); ok {
			id, tail, _ := strings.Cut(rest, "/")
			return tail == "credentials" && endpointIDPattern.MatchString(id)
		}

	case http.MethodPost:
		return path == "/profiles" || path == "/endpoints" || path == "/operations"

	case http.MethodPatch:
		if id, ok := strings.CutPrefix(path, "/profiles/"); ok {
			return profileIDPattern.MatchString(id)
		}

	case http.MethodPut:
		if rest, ok := strings.CutPrefix(path, "/profiles/"); ok {
			id, tail, _ := strings.Cut(rest, "/")
			return tail == "recovery" && profileIDPattern.MatchString(id)
		}

	case http.MethodDelete:
		if id, ok := strings.CutPrefix(path, "/endpoints/"); ok {
			return endpointIDPattern.MatchString(id)
		}
	}

	return false
}

func desktopDispatch(handler http.Handler, request DesktopRequest) (DesktopResponse, error) {
	recorder := httptest.NewRecorder()

	// The allowlist comes first: httptest.NewRequest panics on a malformed method or target.
	if !desktopRouteAllowed(request.Method, request.Path) {
		fail(recorder, http.StatusForbidden, CodeIPCOperationDenied, "Operation is not available through desktop IPC")
	} else {
		req := httptest.NewRequest(request.Method, "http://127.0.0.1/api/v1"+request.Path,
			bytes.NewReader(request.Body))

		if request.Method == http.MethodPost || request.Method == http.MethodPatch || request.Method == http.MethodPut {
			req.Header.Set("Content-Type", "application/json")
		}

		handler.ServeHTTP(recorder, req)
	}

	body := recorder.Body.Bytes()
	if len(bytes.TrimSpace(body)) == 0 {
		body = []byte("null")
	}

	// Too large for one frame: the session goes on, and the desktop sees why.
	if len(body) > maxDesktopReply {
		tooLarge := httptest.NewRecorder()
		fail(tooLarge, http.StatusInternalServerError, CodeIPCReplyTooLarge,
			"The reply is larger than the desktop IPC allows")

		return DesktopResponse{Version: desktopIPCVersion, Status: tooLarge.Code,
			Body: json.RawMessage(tooLarge.Body.Bytes())}, nil
	}

	if !json.Valid(body) {
		return DesktopResponse{}, errors.New("invalid desktop response")
	}

	return DesktopResponse{Version: desktopIPCVersion, Status: recorder.Code, Body: json.RawMessage(body)}, nil
}

// ServeDesktopIPC answers one request per line, one at a time, with one line each. EOF means the
// desktop parent closed its pipe. A malformed request ends the session without a reply.
func ServeDesktopIPC(input io.Reader, output io.Writer, handler http.Handler) error {
	// Full size from the start: a growing buffer would leave copies of an imported config behind.
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, maxDesktopRequest), maxDesktopRequest)

	encoder := json.NewEncoder(output)

	for scanner.Scan() {
		response, err := serveDesktopLine(handler, scanner.Bytes())
		if err != nil {
			return err
		}

		if err := encoder.Encode(response); err != nil {
			return err
		}
	}

	return scanner.Err()
}

func serveDesktopLine(handler http.Handler, line []byte) (DesktopResponse, error) {
	defer clear(line)

	var request DesktopRequest
	defer func() { clear(request.Body) }()

	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&request); err != nil {
		return DesktopResponse{}, errors.New("malformed desktop request")
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		clear(extra)
		return DesktopResponse{}, errors.New("trailing desktop request data")
	}

	if request.Version != desktopIPCVersion {
		return DesktopResponse{}, errors.New("unsupported desktop IPC version")
	}

	return desktopDispatch(handler, request)
}
