package socks5

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func recordTTL(name string, kind int, data string, ttl int64) string {
	return fmt.Sprintf(`{"name":"%s.","type":%d,"TTL":%d,"data":"%s"}`, name, kind, ttl, data)
}

// countingDoH answers every query with body(n), n counting from 1, after hold(n), and returns a
// constructor of resolvers sharing one cache over that route.
func countingDoH(t *testing.T, body func(n int32) (int, string), hold func(n int32)) (*route, *atomic.Int32, *DNSCache,
	func(func(netip.Addr) bool) ResolveFunc) {
	t.Helper()

	cert, roots := testCertificate(t, dohName)

	var queries atomic.Int32

	via := &route{server: dohServer(t, cert, func(w http.ResponseWriter, _ *http.Request) {
		n := queries.Add(1)
		if hold != nil {
			hold(n)
		}

		status, text := body(n)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(text))
	}, true)}

	cache := NewDNSCache()

	return via, &queries, cache, func(accept func(netip.Addr) bool) ResolveFunc {
		return newCachingResolver(via.dial, roots, accept, cache)
	}
}

func okAnswer(ttl int64, ips ...string) func(int32) (int, string) {
	records := make([]string, 0, len(ips))
	for _, ip := range ips {
		records = append(records, recordTTL("example.com", 1, ip, ttl))
	}

	return func(int32) (int, string) { return http.StatusOK, answer("example.com", records...) }
}

func (r *route) dials() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.dialed)
}

// One query for the clients of a route until the TTL ends, whatever the name's case or final dot.
func TestCachingResolverKeepsAnswersForTheirTTL(t *testing.T) {
	via, queries, _, resolver := countingDoH(t, okAnswer(1, "93.184.216.34"), nil)
	resolve := resolver(nil)

	for _, name := range []string{"example.com", "EXAMPLE.com.", "example.com"} {
		if ip, err := resolve(context.Background(), name); err != nil || ip.String() != "93.184.216.34" {
			t.Fatalf("%s: %v %v", name, ip, err)
		}
	}

	if queries.Load() != 1 || via.dials() != 1 {
		t.Fatalf("%d queries, %d streams for one name", queries.Load(), via.dials())
	}

	time.Sleep(1100 * time.Millisecond)

	if _, err := resolve(context.Background(), "example.com"); err != nil || queries.Load() != 2 {
		t.Fatalf("an expired answer was served: %d queries, %v", queries.Load(), err)
	}
}

func TestCachingResolverKeepsNoFailure(t *testing.T) {
	for name, tt := range map[string]func(int32) (int, string){
		"no TTL":  okAnswer(0, "93.184.216.34"),
		"refused": func(int32) (int, string) { return http.StatusInternalServerError, "" },
		"no address": func(int32) (int, string) {
			return http.StatusOK, answer("example.com", recordTTL("example.com", 28, "2001:db8::1", 60))
		},
		// Addresses no route could use are no answer either.
		"IPv6 in an A record": func(int32) (int, string) {
			return http.StatusOK, answer("example.com", recordTTL("example.com", 1, "2001:db8::1", 60))
		},
		"private only": func(int32) (int, string) {
			return http.StatusOK, answer("example.com", recordTTL("example.com", 1, "10.0.0.1", 60),
				recordTTL("example.com", 1, "192.168.1.1", 60))
		},
		"NXDOMAIN": func(int32) (int, string) {
			return http.StatusOK, `{"Status":3,"TC":false,"Question":[{"name":"example.com.","type":1}]}`
		},
	} {
		t.Run(name, func(t *testing.T) {
			_, queries, cache, resolver := countingDoH(t, tt, nil)
			resolve := resolver(nil)

			_, first := resolve(context.Background(), "example.com")
			_, second := resolve(context.Background(), "example.com")

			if queries.Load() != 2 || len(cache.entries) != 0 || (name == "no TTL") != (first == nil && second == nil) {
				t.Fatalf("%d queries, %d kept: %v, %v", queries.Load(), len(cache.entries), first, second)
			}
		})
	}
}

// The policy applies to kept addresses as to fresh ones, per lookup.
func TestCachingResolverFiltersKeptAnswers(t *testing.T) {
	_, queries, _, resolver := countingDoH(t, okAnswer(60, "1.1.1.1", "10.0.0.1", "1.0.0.1"), nil)

	if ip, err := resolver(nil)(context.Background(), "example.com"); err != nil || ip.String() != "1.1.1.1" {
		t.Fatalf("resolved %v, %v", ip, err)
	}

	refuse := func(ip netip.Addr) bool { return ip.String() != "1.1.1.1" }
	if ip, err := resolver(refuse)(context.Background(), "example.com"); err != nil || ip.String() != "1.0.0.1" {
		t.Fatalf("a kept answer skipped no refused address: %v, %v", ip, err)
	}

	none := func(netip.Addr) bool { return false }
	if _, err := resolver(none)(context.Background(), "example.com"); !errors.Is(err, errDNSNoAnswer) {
		t.Fatalf("refused kept addresses taken: %v", err)
	}

	if queries.Load() != 1 {
		t.Fatalf("%d queries", queries.Load())
	}
}

// Concurrent lookups of a name share one query, and one stream.
func TestCachingResolverSharesOneQuery(t *testing.T) {
	via, queries, _, resolver := countingDoH(t, okAnswer(60, "93.184.216.34"),
		func(int32) { time.Sleep(300 * time.Millisecond) })
	resolve := resolver(nil)

	const lookups = 8

	var wg sync.WaitGroup

	errs := make(chan error, lookups)

	for range lookups {
		wg.Add(1)

		go func() {
			defer wg.Done()

			if ip, err := resolve(context.Background(), "example.com"); err != nil || ip.String() != "93.184.216.34" {
				errs <- fmt.Errorf("%v %v", ip, err)
			}
		}()
	}

	wg.Wait()
	close(errs)

	for err := range errs {
		t.Fatal(err)
	}

	if queries.Load() != 1 || via.dials() != 1 {
		t.Fatalf("%d queries, %d streams for concurrent lookups", queries.Load(), via.dials())
	}
}

// A lookup waiting on a query whose caller went away asks again instead of taking its failure.
func TestCachingResolverRetriesAnAbandonedQuery(t *testing.T) {
	arrived := make(chan struct{})
	release := make(chan struct{})

	_, queries, cache, resolver := countingDoH(t, okAnswer(60, "93.184.216.34"), func(n int32) {
		if n == 1 {
			close(arrived)
			<-release
		}
	})
	t.Cleanup(func() { close(release) })

	resolve := resolver(nil)

	leader, cancel := context.WithCancel(context.Background())
	leaderErr := make(chan error, 1)

	go func() {
		_, err := resolve(leader, "example.com")
		leaderErr <- err
	}()

	<-arrived

	joined := make(chan struct{})
	cache.waiting = func(string) { close(joined) }

	waiter := make(chan error, 1)

	go func() {
		ip, err := resolve(context.Background(), "example.com")
		if err == nil && ip.String() != "93.184.216.34" {
			err = fmt.Errorf("resolved %v", ip)
		}

		waiter <- err
	}()

	// The waiter is queued behind the first query before its caller leaves.
	<-joined
	cancel()

	if err := <-leaderErr; err == nil {
		t.Fatal("the abandoned query succeeded")
	}

	select {
	case err := <-waiter:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the waiter never got an answer")
	}

	if queries.Load() != 2 {
		t.Fatalf("%d queries", queries.Load())
	}
}

// The TTL counts from the answer's arrival: a wait for the stream's exit longer than the TTL leaves
// nothing to keep.
func TestCachingResolverCountsTheTTLFromTheAnswer(t *testing.T) {
	cert, roots := testCertificate(t, dohName)

	var queries atomic.Int32

	via := &route{server: dohServer(t, cert, func(w http.ResponseWriter, _ *http.Request) {
		queries.Add(1)
		_, _ = w.Write([]byte(answer("example.com", recordTTL("example.com", 1, "93.184.216.34", 1))))
	}, true)}

	dial := func(ctx context.Context, destination netip.AddrPort) (Stream, error) {
		s, err := via.dial(ctx, destination)
		if err != nil {
			return nil, err
		}

		return &exitingStream{routeStream: s.(*routeStream), exited: make(chan struct{}), delay: 1500 * time.Millisecond}, nil
	}

	resolve := newCachingResolver(dial, roots, nil, NewDNSCache())

	for range 2 {
		if _, err := resolve(context.Background(), "example.com"); err != nil {
			t.Fatal(err)
		}
	}

	if queries.Load() != 2 {
		t.Fatalf("an answer older than its TTL was kept: %d queries", queries.Load())
	}
}

// A query that never finishes still releases its name and answers the lookup waiting on it.
func TestDNSCacheReleasesAPanickedQuery(t *testing.T) {
	cache := NewDNSCache()

	joined := make(chan struct{})
	cache.waiting = func(string) { close(joined) }

	go func() {
		defer func() { _ = recover() }()

		_, _ = cache.lookup(context.Background(), "example.com", func(context.Context) ([]netip.Addr, time.Time, error) {
			<-joined
			panic("query failed")
		})
	}()

	waiter := make(chan error, 1)

	go func() {
		// Queued behind the first lookup's query, which stays in flight until joined closes.
		for {
			cache.mu.Lock()
			_, inflight := cache.inflight["example.com"]
			cache.mu.Unlock()

			if inflight {
				break
			}

			time.Sleep(time.Millisecond)
		}

		_, err := cache.lookup(context.Background(), "example.com", nil)
		waiter <- err
	}()

	select {
	case err := <-waiter:
		if !errors.Is(err, errDNSQueryUnfinished) {
			t.Fatalf("the waiting lookup: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a panicked query left its waiter hanging")
	}

	cache.mu.Lock()
	inflight, kept := len(cache.inflight), len(cache.entries)
	cache.mu.Unlock()

	if inflight != 0 || kept != 0 {
		t.Fatalf("%d in flight, %d kept after a panic", inflight, kept)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := cache.lookup(canceled, "example.com", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled lookup: %v", err)
	}
}

// An answer whose address a CONNECT could not reach is asked again; another address keeps it.
func TestDNSCacheForget(t *testing.T) {
	_, queries, cache, resolver := countingDoH(t, okAnswer(60, "93.184.216.34"), nil)
	resolve := resolver(nil)

	if _, err := resolve(context.Background(), "example.com"); err != nil {
		t.Fatal(err)
	}

	cache.Forget("example.com", netip.MustParseAddr("93.184.216.35"), nil)

	if _, err := resolve(context.Background(), "example.com"); err != nil || queries.Load() != 1 {
		t.Fatalf("another address dropped the answer: %d queries, %v", queries.Load(), err)
	}

	cache.Forget("Example.COM.", netip.MustParseAddr("93.184.216.34"), nil)

	if _, err := resolve(context.Background(), "example.com"); err != nil || queries.Load() != 2 {
		t.Fatalf("a forgotten answer was served: %d queries, %v", queries.Load(), err)
	}

	(*DNSCache)(nil).Forget("example.com", netip.MustParseAddr("93.184.216.34"), nil)
}

var errUnreachable = errors.New("destination unreachable")

// A client's failed CONNECT to the address its lookup gave drops the kept answer only when the
// address is at fault.
func TestForgetUnreachable(t *testing.T) {
	_, queries, cache, resolver := countingDoH(t, okAnswer(60, "93.184.216.34"), nil)
	unreachable := func(err error) bool { return errors.Is(err, errUnreachable) }

	client := func(dialErr error) {
		t.Helper()

		dial := func(context.Context, netip.AddrPort) (Stream, error) { return nil, dialErr }
		dial, resolve := ForgetUnreachable(dial, resolver(nil), cache, nil, unreachable)

		ip, err := resolve(context.Background(), "example.com")
		if err != nil {
			t.Fatal(err)
		}

		if _, err := dial(context.Background(), netip.AddrPortFrom(ip, 443)); !errors.Is(err, dialErr) {
			t.Fatalf("dial: %v", err)
		}
	}

	client(errors.New("busy"))
	client(errors.New("busy"))

	if queries.Load() != 1 {
		t.Fatalf("a busy runtime dropped the answer: %d queries", queries.Load())
	}

	// The first takes the kept answer and drops it; the second asks again.
	client(errUnreachable)
	client(errUnreachable)

	if queries.Load() != 2 {
		t.Fatalf("an unreachable address was kept: %d queries", queries.Load())
	}

	// A dial to another address, or without a lookup, leaves the answer.
	dial := func(context.Context, netip.AddrPort) (Stream, error) { return nil, errUnreachable }
	other, resolve := ForgetUnreachable(dial, resolver(nil), cache, nil, unreachable)

	if _, err := resolve(context.Background(), "example.com"); err != nil {
		t.Fatal(err)
	}

	_, _ = other(context.Background(), netip.MustParseAddrPort("93.184.216.35:443"))

	direct, _ := ForgetUnreachable(dial, resolver(nil), cache, nil, unreachable)
	_, _ = direct(context.Background(), netip.MustParseAddrPort("93.184.216.34:443"))

	if _, ok := cache.entries["example.com"]; !ok || queries.Load() != 3 {
		t.Fatalf("the answer was dropped: %d queries", queries.Load())
	}
}

// An unreachable address leaves the answer's other addresses: the next lookup takes the next one with
// no new query. The last allowed address gone, the answer goes.
func TestForgetOneAddress(t *testing.T) {
	_, queries, cache, resolver := countingDoH(t, okAnswer(60, "93.184.216.34", "93.184.216.35", "93.184.216.36"), nil)
	refused := netip.MustParseAddr("93.184.216.36")
	accept := func(ip netip.Addr) bool { return ip != refused }
	resolve := resolver(accept)

	lookup := func(want string, wantQueries int32) {
		t.Helper()

		ip, err := resolve(context.Background(), "example.com")
		if err != nil || ip.String() != want || queries.Load() != wantQueries {
			t.Fatalf("got %v (%v) after %d queries, want %s after %d", ip, err, queries.Load(), want, wantQueries)
		}
	}

	lookup("93.184.216.34", 1)

	cache.Forget("example.com", netip.MustParseAddr("93.184.216.34"), accept)
	lookup("93.184.216.35", 1)

	// Only a refused address would be left: asked again.
	cache.Forget("example.com", netip.MustParseAddr("93.184.216.35"), accept)

	if _, ok := cache.entries["example.com"]; ok {
		t.Fatal("an answer with no allowed address was kept")
	}

	lookup("93.184.216.34", 2)
}

func TestDNSCacheBounds(t *testing.T) {
	cache := NewDNSCache()
	ip := []netip.Addr{netip.MustParseAddr("93.184.216.34")}

	cache.keep("expired.example.com", ip, time.Now().Add(time.Nanosecond))
	time.Sleep(time.Millisecond)

	for i := range dnsCacheMaxEntries + 10 {
		cache.keep(fmt.Sprintf("n%d.example.com", i), ip, time.Now().Add(time.Minute))

		if len(cache.entries) > dnsCacheMaxEntries {
			t.Fatalf("%d entries kept", len(cache.entries))
		}
	}

	if _, ok := cache.entries["expired.example.com"]; ok {
		t.Fatal("an expired entry outlived a full cache")
	}

	cache.keep("far.example.com", ip, time.Now().Add(time.Hour))
	if left := time.Until(cache.entries["far.example.com"].expires); left > dnsCacheMaxTTL {
		t.Fatalf("kept for %v", left)
	}

	// A huge TTL is clamped before it is converted.
	addresses, ttl, err := parseDNSAddresses([]byte(answer("example.com",
		recordTTL("example.com", 1, "93.184.216.34", 1<<62))), "example.com")
	if err != nil || len(addresses) != 1 || ttl != dnsCacheMaxTTL {
		t.Fatalf("TTL %v, %v", ttl, err)
	}
}

// The shortest TTL on the way counts, aliases included.
func TestDNSAnswerTTL(t *testing.T) {
	for name, tt := range map[string]struct {
		records []string
		want    time.Duration
	}{
		"address": {[]string{recordTTL("example.com", 1, "93.184.216.34", 300)}, 300 * time.Second},
		"shortest": {[]string{recordTTL("example.com", 1, "93.184.216.34", 300),
			recordTTL("example.com", 1, "93.184.216.35", 20)}, 20 * time.Second},
		"alias": {[]string{recordTTL("example.com", 5, "cdn.example.net.", 30),
			recordTTL("cdn.example.net", 1, "93.184.216.34", 300)}, 30 * time.Second},
		"missing":  {[]string{`{"name":"example.com.","type":1,"data":"93.184.216.34"}`}, 0},
		"negative": {[]string{recordTTL("example.com", 1, "93.184.216.34", -5)}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			_, ttl, err := parseDNSAddresses([]byte(answer("example.com", tt.records...)), "example.com")
			if err != nil || ttl != tt.want {
				t.Fatalf("TTL %v, want %v: %v", ttl, tt.want, err)
			}
		})
	}
}
