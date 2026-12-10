package control

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func desktopLine(t *testing.T, request DesktopRequest) string {
	t.Helper()

	request.Version = desktopIPCVersion

	data, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}

	return string(data) + "\n"
}

func TestDesktopReaderLeavesAFullQueueWhenTheSessionEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	s := &desktopSession{ctx: ctx, slots: make(chan struct{}, 1), failed: make(chan error, 1)}
	s.slots <- struct{}{}

	read := make(chan error, 1)
	go func() {
		read <- s.read(strings.NewReader(desktopLine(t, DesktopRequest{ID: 1, Method: http.MethodGet, Path: "/health"})))
	}()

	select {
	case err := <-read:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the reader kept waiting for a slot of an ended session")
	}
}

func TestDesktopIPCDropsAChangeQueuedAtTheEnd(t *testing.T) {
	input, writer := io.Pipe()
	t.Cleanup(func() { _ = writer.Close() })

	var changes atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if changes.Add(1) == 1 {
			close(started)
			<-release
		}
		respond(w, http.StatusOK, nil)
	})

	ended := make(chan error, 1)
	go func() {
		ended <- ServeDesktopIPCWithShutdown(input, io.Discard, handler, func() { close(release) })
	}()

	for id := range uint64(2) {
		if _, err := io.WriteString(writer, desktopLine(t, DesktopRequest{ID: id + 1, Method: http.MethodPost, Path: "/profiles",
			Body: json.RawMessage(`{}`)})); err != nil {
			t.Fatal(err)
		}
	}

	<-started
	_ = writer.Close()

	select {
	case err := <-ended:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the session did not end")
	}

	if n := changes.Load(); n != 1 {
		t.Fatalf("%d changes ran; the one queued at the end must not", n)
	}
}

func TestADesktopChangeIsQueuedOnlyBehindOneNotEnded(t *testing.T) {
	s := &desktopSession{ctx: context.Background()}

	first, _ := s.start(true)
	read, _ := s.start(false)
	second, _ := s.start(true)
	third, _ := s.start(true)

	if first.after != nil || first.queued || read != nil || second.after != first.done || !second.queued ||
		third.after != second.done || !third.queued {
		t.Fatal("changes read while others run are not queued in order")
	}

	close(first.done)
	close(second.done)
	close(third.done)

	if fourth, _ := s.start(true); fourth.after != third.done || fourth.queued {
		t.Fatal("a change read after the last one ended is queued")
	}

	s.close()

	if turn, started := s.start(true); started || turn != nil {
		t.Fatal("a change started in a closed session")
	}
}

// The desktop sends a change once the one before it is answered: it is not queued, so it runs at EOF.
func TestDesktopIPCAnswersAChangeSentAfterTheLastReplyAtEOF(t *testing.T) {
	release := make(chan struct{})
	var calls atomic.Int32

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 2 {
			<-release
		}
		respond(w, http.StatusOK, nil)
	})

	p := openDesktopPipe(t, handler)
	p.send(DesktopRequest{ID: 1, Method: http.MethodPost, Path: "/profiles"})

	if reply := p.reply(); reply.ID != 1 {
		t.Fatalf("reply: %+v", reply)
	}

	p.send(DesktopRequest{ID: 2, Method: http.MethodPost, Path: "/profiles"})
	p.input.Close()

	select {
	case err := <-p.served:
		t.Fatalf("ended without the change sent after the last reply: %v", err)
	case <-time.After(100 * time.Millisecond):
	}

	close(release)

	if reply := p.reply(); reply.ID != 2 {
		t.Fatalf("reply: %+v", reply)
	}

	if err := p.end(); err != nil {
		t.Fatal(err)
	}
}

func TestDesktopIPCRunsChangesInTheOrderRead(t *testing.T) {
	const changes = 6

	release := make(chan struct{})
	var mu sync.Mutex
	var order []string
	var running atomic.Int32

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if running.Add(1) != 1 {
			t.Error("two changes ran at once")
		}
		defer running.Add(-1)

		var body struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&body)

		mu.Lock()
		order = append(order, body.Name)
		first := len(order) == 1
		mu.Unlock()

		if first {
			<-release
		}
		respond(w, http.StatusOK, nil)
	})

	p := openDesktopPipe(t, handler)

	var want []string
	for id := range uint64(changes) {
		name := string(rune('a' + id))
		want = append(want, name)
		p.send(DesktopRequest{ID: id + 1, Method: http.MethodPost, Path: "/profiles", Body: json.RawMessage(`{"name":"` + name + `"}`)})
	}

	time.Sleep(50 * time.Millisecond)
	close(release)

	for range changes {
		p.reply()
	}

	if err := p.end(); err != nil {
		t.Fatal(err)
	}

	if strings.Join(order, "") != strings.Join(want, "") {
		t.Fatalf("changes ran as %v, read as %v", order, want)
	}
}

type observedInput struct {
	net.Conn
	reading atomic.Int32
}

func (in *observedInput) Read(p []byte) (int, error) {
	in.reading.Add(1)
	defer in.reading.Add(-1)

	return in.Conn.Read(p)
}

func TestDesktopIPCStopsAReaderItCanInterrupt(t *testing.T) {
	server, client := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })

	input := &observedInput{Conn: server}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("not JSON")) })

	ended := make(chan error, 1)
	go func() { ended <- ServeDesktopIPCWithShutdown(input, io.Discard, handler, nil) }()

	if _, err := io.WriteString(client, desktopLine(t, DesktopRequest{ID: 1, Method: http.MethodGet, Path: "/health"})); err != nil {
		t.Fatal(err)
	}

	select {
	case err := <-ended:
		if err == nil {
			t.Fatal("ended without an error")
		}
	case <-time.After(desktopReaderWait + 3*time.Second):
		t.Fatal("the session did not end")
	}

	if input.reading.Load() != 0 {
		t.Fatal("the session ended with its reader still reading")
	}
}
