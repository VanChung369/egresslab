package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

const (
	desktopIPCVersion = 2
	maxDesktopRequest = 32 * 1024
	maxDesktopReply   = 1024 * 1024

	// maxDesktopInFlight is the supervisor's cap too: past it the reader waits instead of reading on.
	maxDesktopInFlight = 8

	// desktopReaderWait bounds the wait for a reader whose input was told to stop.
	desktopReaderWait = 2 * time.Second
)

var ErrControllerRunning = errors.New("another EgressLab controller is using this data directory")

const ExitControllerRunning = 3

// desktopPageQuery is the only query desktop IPC passes on: a page of a list.
var (
	desktopPageQuery   = regexp.MustCompile(`^limit=[1-9][0-9]{0,2}&offset=(0|[1-9][0-9]{0,6})$`)
	desktopRangeQuery  = regexp.MustCompile(`^range=(live|hour|day)$`)
	desktopEventsQuery = regexp.MustCompile(`^after=(0|[1-9][0-9]{0,18})$`)
)

var desktopOperationIDPattern = regexp.MustCompile(`^op_[0-9a-f]{32}$`)

func ValidDesktopOperationID(id string) bool { return desktopOperationIDPattern.MatchString(id) }

// ID pairs a reply with its request: replies come back in the order they finish.
type DesktopRequest struct {
	Version int             `json:"version"`
	ID      uint64          `json:"id"`
	Method  string          `json:"method"`
	Path    string          `json:"path"`
	Body    json.RawMessage `json:"body"`
}

type DesktopResponse struct {
	Version int             `json:"version"`
	ID      uint64          `json:"id"`
	Status  int             `json:"status"`
	Body    json.RawMessage `json:"body"`
}

// LockControllerStore admits one writer of root's Store, HTTP or desktop.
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
			"/dashboard", "/topology", "/metrics", "/metrics/history", "/ip-status", "/events", "/diagnostics",
			"/shell-snapshot":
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
		if id, ok := strings.CutPrefix(path, "/endpoints/"); ok {
			return endpointIDPattern.MatchString(id)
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

func desktopDispatch(ctx context.Context, handler http.Handler, request DesktopRequest) (DesktopResponse, error) {
	recorder := httptest.NewRecorder()

	// The allowlist comes first: httptest.NewRequest panics on a malformed method or target.
	if !desktopRouteAllowed(request.Method, request.Path) {
		fail(recorder, http.StatusForbidden, CodeIPCOperationDenied, "Operation is not available through desktop IPC")
	} else {
		req := httptest.NewRequestWithContext(ctx, request.Method, "http://127.0.0.1/api/v1"+request.Path,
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

// ServeDesktopIPC answers one request per line with one line each. Reads run side by side; changes run
// one at a time, in the order they were read. EOF means the desktop parent closed
// its pipe. A malformed request, or a reply that cannot be sent, ends the session once the requests
// still running are answered; the malformed request gets no reply, and neither does a change still
// waiting for another one when the session ends.
func ServeDesktopIPC(input io.Reader, output io.Writer, handler http.Handler) error {
	return ServeDesktopIPCWithShutdown(input, output, handler, nil)
}

// ServeDesktopIPCWithShutdown cancels the requests and starts shutdown when the pipe ends, before
// waiting for in-flight replies. An input with read deadlines, as a pollable pipe, is then stopped and
// its reader waited for, within desktopReaderWait; any other reader is left to the process's exit.
func ServeDesktopIPCWithShutdown(input io.Reader, output io.Writer, handler http.Handler, shutdown func()) error {
	ctx, cancel := context.WithCancel(context.Background())
	session := &desktopSession{ctx: ctx, handler: handler, encoder: json.NewEncoder(output),
		slots: make(chan struct{}, maxDesktopInFlight), failed: make(chan error, 1)}

	read := make(chan error, 1)
	go func() { read <- session.read(input) }()

	var err error
	readerDone := false
	select {
	case err = <-read:
		readerDone = true
	case err = <-session.failed:
	}

	session.close()
	cancel()
	if shutdown != nil {
		shutdown()
	}
	session.running.Wait()

	if !readerDone {
		stopDesktopReader(input, read)
	}

	if err == nil {
		select {
		case err = <-session.failed:
		default:
		}
	}

	return err
}

func stopDesktopReader(input io.Reader, read <-chan error) {
	deadlined, ok := input.(interface{ SetReadDeadline(time.Time) error })
	if !ok || deadlined.SetReadDeadline(time.Now()) != nil {
		return
	}

	timer := time.NewTimer(desktopReaderWait)
	defer timer.Stop()

	select {
	case <-read:
	case <-timer.C:
	}
}

type desktopSession struct {
	ctx     context.Context
	handler http.Handler
	encoder *json.Encoder
	writing sync.Mutex
	slots   chan struct{}
	failed  chan error

	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
	// lastChange is closed when the last change read so far has ended.
	lastChange chan struct{}
}

// desktopTurn is a change's place in line: it runs once after is closed and closes done when it ends.
type desktopTurn struct {
	after  <-chan struct{}
	done   chan struct{}
	queued bool
}

func (s *desktopSession) read(input io.Reader) error {
	// Full size from the start: a growing buffer would leave copies of an imported config behind.
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, maxDesktopRequest), maxDesktopRequest)

	for scanner.Scan() {
		request, err := decodeDesktopLine(scanner.Bytes())
		if err != nil {
			return err
		}

		select {
		case s.slots <- struct{}{}:
		case <-s.ctx.Done():
			clear(request.Body)
			return nil
		}

		turn, started := s.start(desktopChanges(request.Method, request.Path))
		if !started {
			<-s.slots
			clear(request.Body)
			return nil
		}

		go s.serve(request, turn)
	}

	return scanner.Err()
}

// start is false once the session is closing; ServeDesktopIPC then waits for what already started. A
// change gets its turn after the one read before it, and is queued if that one has not ended yet.
func (s *desktopSession) start(change bool) (*desktopTurn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil, false
	}

	s.running.Add(1)

	if !change {
		return nil, true
	}

	turn := &desktopTurn{after: s.lastChange, done: make(chan struct{})}
	if turn.after != nil {
		select {
		case <-turn.after:
		default:
			turn.queued = true
		}
	}

	s.lastChange = turn.done

	return turn, true
}

func (s *desktopSession) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *desktopSession) serve(request DesktopRequest, turn *desktopTurn) {
	defer s.running.Done()
	defer func() { <-s.slots }()
	defer clear(request.Body)

	endTurn := func() {}

	if turn != nil {
		endTurn = sync.OnceFunc(func() { close(turn.done) })
		defer endTurn()

		if turn.after != nil {
			<-turn.after
		}

		// Queued behind another change while the session ended: it never starts, and gets no reply.
		if turn.queued && s.ctx.Err() != nil {
			return
		}
	}

	response, err := desktopDispatch(s.ctx, s.handler, request)

	// Before the reply: a change sent once this one is answered is never queued.
	endTurn()

	if err == nil {
		response.ID = request.ID

		s.writing.Lock()
		err = s.encoder.Encode(response)
		s.writing.Unlock()
	}

	if err != nil {
		select {
		case s.failed <- err:
		default:
		}
	}
}

// desktopChanges: every method but GET, and a credentials read, which writes the endpoint's nonce on
// first use and must not overlap a deletion.
func desktopChanges(method, path string) bool {
	return method != http.MethodGet || strings.HasSuffix(path, "/credentials")
}

// decodeDesktopLine clears line, whatever it holds; the caller clears the request's Body.
func decodeDesktopLine(line []byte) (DesktopRequest, error) {
	defer clear(line)

	if err := rejectRepeatedKeys(line, true); err != nil {
		return DesktopRequest{}, errors.New("malformed desktop request")
	}

	var request DesktopRequest

	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&request); err != nil {
		clear(request.Body)
		return DesktopRequest{}, errors.New("malformed desktop request")
	}

	var extra json.RawMessage
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		clear(extra)
		clear(request.Body)
		return DesktopRequest{}, errors.New("trailing desktop request data")
	}

	if request.Version != desktopIPCVersion || request.ID == 0 {
		clear(request.Body)
		return DesktopRequest{}, errors.New("unsupported desktop IPC version or no request ID")
	}

	return request, nil
}
