package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)

func sample(listener string, at time.Duration, sent, received int64) Sample {
	return Sample{ListenerID: listener, SampledAt: t0.Add(at), Counters: Counters{BytesSent: sent, BytesReceived: received}}
}

func TestBetween(t *testing.T) {
	rate, ok := Between(sample("a", 0, 100, 1000), sample("a", 2*time.Second, 300, 5000))
	if !ok || rate.Upload != 100 || rate.Download != 2000 {
		t.Fatalf("%+v %v", rate, ok)
	}

	for name, pair := range map[string][2]Sample{
		"another listener": {sample("a", 0, 0, 0), sample("b", time.Second, 10, 10)},
		"no listener":      {sample("", 0, 0, 0), sample("", time.Second, 10, 10)},
		"no time":          {sample("a", time.Second, 0, 0), sample("a", time.Second, 10, 10)},
		"time back":        {sample("a", time.Second, 0, 0), sample("a", 0, 10, 10)},
		"sent went down":   {sample("a", 0, 10, 0), sample("a", time.Second, 5, 10)},
		"received down":    {sample("a", 0, 0, 10), sample("a", time.Second, 10, 5)},
	} {
		if rate, ok := Between(pair[0], pair[1]); ok {
			t.Errorf("%s: %+v", name, rate)
		}
	}
}

func reading(listener, endpoint string, sent, received int64) Reading {
	return Reading{ListenerID: listener, EndpointID: endpoint, ProfileID: "p", Protocol: "socks5",
		Counters: Counters{BytesSent: sent, BytesReceived: received, Accepted: 1}}
}

func TestARestartStartsANewSeries(t *testing.T) {
	h := NewHistory()

	h.Record(t0, []Reading{reading("one", "e", 0, 0)})
	h.Record(t0.Add(time.Second), []Reading{reading("one", "e", 100, 1000)})
	h.Record(t0.Add(2*time.Second), nil)
	h.Record(t0.Add(3*time.Second), []Reading{reading("two", "e", 5, 50)})

	_, items, totals := h.Current()
	if len(items) != 1 || items[0].ListenerID != "two" || items[0].Rate != nil {
		t.Fatalf("%+v", items)
	}

	// The ended listener's bytes stay in the totals.
	if totals.BytesSent != 105 || totals.BytesReceived != 1050 || totals.Accepted != 2 {
		t.Fatalf("%+v", totals)
	}

	h.Record(t0.Add(4*time.Second), []Reading{reading("two", "e", 15, 250)})

	_, items, totals = h.Current()
	if items[0].Rate == nil || items[0].Rate.Upload != 10 || items[0].Rate.Download != 200 || totals.Download != 200 {
		t.Fatalf("%+v %+v", items, totals)
	}

	views, _ := h.Range(RangeLive, t0.Add(4*time.Second))
	if len(views) != 2 || views[0].ListenerID != "one" || views[0].EndedAt == nil || views[1].EndedAt != nil {
		t.Fatalf("%+v", views)
	}

	// A listener that ended does not come back under its ID.
	h.Record(t0.Add(5*time.Second), []Reading{reading("one", "e", 1, 1), reading("two", "e", 15, 250)})

	if _, items, _ := h.Current(); len(items) != 1 {
		t.Fatalf("%+v", items)
	}
}

func TestRangesKeepTheirSlots(t *testing.T) {
	h := NewHistory()

	for i := range 3 * 3600 {
		h.Record(t0.Add(time.Duration(i)*time.Second), []Reading{reading("one", "e", int64(i), int64(i))})
	}

	now := t0.Add(3*3600*time.Second - time.Second)

	ranged, _ := h.Range(RangeLive, now)
	live := ranged[0].Samples
	// The recent ring's oldest sample, on its slot here, to the latest.
	if len(live) != 91 || !live[len(live)-1].SampledAt.Equal(now) || !live[0].SampledAt.Equal(now.Add(-179*time.Second)) {
		t.Fatalf("live: %d samples, from %v to %v", len(live), live[0].SampledAt, live[len(live)-1].SampledAt)
	}

	for _, s := range live[1 : len(live)-1] {
		if s.SampledAt.Unix()%2 != 0 {
			t.Fatalf("live sample off its slot: %v", s.SampledAt)
		}
	}

	ranged, _ = h.Range(RangeHour, now)
	hour := ranged[0].Samples
	if len(hour) != 61 {
		t.Fatalf("hour: %d samples", len(hour))
	}

	ranged, _ = h.Range(RangeDay, now)
	day := ranged[0].Samples
	if len(day) != 13 {
		t.Fatalf("day: %d samples", len(day))
	}

	for _, s := range day[:len(day)-1] {
		if s.SampledAt.Minute()%15 != 0 || s.SampledAt.Second() != 0 {
			t.Fatalf("day sample off its slot: %v", s.SampledAt)
		}
	}
}

func TestEndedSeriesAreBounded(t *testing.T) {
	h := NewHistory()

	for i := range maxEndedSeries + 5 {
		at := t0.Add(time.Duration(2*i) * time.Second)
		h.Record(at, []Reading{reading(fmt.Sprint("l", i), "e", 1, 1)})
		h.Record(at.Add(time.Second), nil)
	}

	if status := h.Status(); status.EndedSeries != maxEndedSeries || status.LiveSeries != 0 {
		t.Fatalf("%+v", status)
	}

	if _, ok := h.series["l0"]; ok {
		t.Fatal("the oldest ended series was kept")
	}

	h.Record(t0.Add(keepEnded+time.Hour), nil)

	if status := h.Status(); status.EndedSeries != 0 {
		t.Fatalf("a day later: %+v", status)
	}

	// Their bytes still count.
	if _, _, totals := h.Current(); totals.BytesSent != maxEndedSeries+5 {
		t.Fatalf("%+v", totals)
	}
}

func TestRecentSamplesAreBounded(t *testing.T) {
	h := NewHistory()

	for i := range recentSamples + 10 {
		h.Record(t0.Add(time.Duration(i)*time.Second), []Reading{reading("one", "e", int64(i), 0)})
	}

	s := h.series["one"]
	if len(s.recent.items) != recentSamples {
		t.Fatalf("%d recent samples", len(s.recent.items))
	}

	all := s.recent.all()
	if all[0].BytesSent != 10 || all[len(all)-1].BytesSent != recentSamples+9 {
		t.Fatalf("oldest %d, newest %d", all[0].BytesSent, all[len(all)-1].BytesSent)
	}
}

func TestCollectorSamplesItsSource(t *testing.T) {
	var rounds atomic.Int64

	c := NewCollector(func() (time.Time, []Reading) {
		n := rounds.Add(1)
		return t0.Add(time.Duration(n) * time.Second), []Reading{reading("one", "e", n*10, n*100)}
	}, 10*time.Millisecond)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		c.Run(ctx)
		close(done)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for rounds.Load() < 3 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}

	cancel()
	<-done

	at, items, _ := c.History().Current()
	if at == nil || len(items) != 1 || items[0].Rate == nil || items[0].Rate.Upload != 10 || items[0].Rate.Download != 100 {
		t.Fatalf("%v %+v", at, items)
	}
}

func TestRangeKeepsTheLiveSeriesFirst(t *testing.T) {
	h := NewHistory()

	ended := []Reading{}
	for i := range 10 {
		ended = append(ended, reading(fmt.Sprint("ended", i), "e", 1, 1))
	}

	h.Record(t0, ended)

	for i := range 10 {
		h.Record(t0.Add(time.Duration(i+1)*time.Second), ended[i+1:])
	}

	live := []Reading{}
	for i := range MaxRangeSeries + 8 {
		live = append(live, reading(fmt.Sprintf("live%02d", i), "e", 1, 1))
		h.Record(t0.Add(time.Duration(20+i)*time.Second), live)
	}

	views, omitted := h.Range(RangeLive, t0.Add(time.Minute))
	if len(views) != MaxRangeSeries || omitted != 18 {
		t.Fatalf("%d series, %d omitted", len(views), omitted)
	}

	for i, v := range views {
		if v.EndedAt != nil || v.ListenerID != fmt.Sprintf("live%02d", i+8) {
			t.Fatalf("series %d: %s ended %v", i, v.ListenerID, v.EndedAt)
		}
	}
}

func TestTheLargestRangeFitsTheIPCReply(t *testing.T) {
	const ipcReply = 1 << 20 // control's maxDesktopReply

	h := NewHistory()
	full := Counters{ActiveConnections: math.MaxInt64, Accepted: math.MaxInt64, Failures: math.MaxInt64,
		BytesSent: math.MaxInt64, BytesReceived: math.MaxInt64}

	readings := []Reading{}
	for i := range MaxRangeSeries + 4 {
		readings = append(readings, Reading{ListenerID: fmt.Sprintf("lst_%016x", i), EndpointID: fmt.Sprintf("proxy_%016x", i),
			ProfileID: fmt.Sprintf("profile_%016x", i), RuntimeID: "runtime_" + strings.Repeat("f", 32), Protocol: "http-connect",
			Counters: full})
	}

	at := t0.Add(123456789 * time.Nanosecond)
	for range minuteSamples {
		h.Record(at, readings)
		at = at.Add(time.Minute)
	}

	for range recentSamples {
		h.Record(at, readings)
		at = at.Add(time.Second)
	}

	for _, r := range []Range{RangeLive, RangeHour, RangeDay} {
		views, omitted := h.Range(r, at.Add(-time.Second))

		body, err := json.Marshal(map[string]any{"range": r, "window_s": 86400, "resolution_s": 900, "sampled_at": at,
			"omitted": omitted, "series": views})
		if err != nil {
			t.Fatal(err)
		}

		if len(body) >= ipcReply-1024 {
			t.Fatalf("%s: %d bytes", r, len(body))
		}

		t.Logf("%s: %d series, %d bytes", r, len(views), len(body))
	}
}

func TestADelayedRoundIsNotFollowedAtOnce(t *testing.T) {
	const interval = 20 * time.Millisecond

	var rounds atomic.Int64
	ats := make(chan time.Time, 8)

	c := NewCollector(func() (time.Time, []Reading) {
		if rounds.Add(1) == 1 {
			time.Sleep(3 * interval)
		}

		at := time.Now()
		ats <- at

		return at, nil
	}, interval)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		c.Run(ctx)
		close(done)
	}()

	first, second := <-ats, <-ats
	cancel()
	<-done

	if gap := second.Sub(first); gap < interval {
		t.Fatalf("rounds %v apart", gap)
	}
}

// A listener that ran between two day slots keeps its first and last samples, so its bytes count.
func TestAShortListenerKeepsItsBytesInADay(t *testing.T) {
	h := NewHistory()

	start := t0.Add(16 * time.Minute)
	for i := range 13 * 60 {
		h.Record(start.Add(time.Duration(i)*time.Second), []Reading{reading("short", "e", int64(i), int64(1000*i))})
	}

	h.Record(start.Add(13*time.Minute), nil)

	views, _ := h.Range(RangeDay, start.Add(time.Hour))
	if len(views) != 1 {
		t.Fatalf("%+v", views)
	}

	samples := views[0].Samples
	if len(samples) != 2 || !samples[0].SampledAt.Equal(start) || samples[1].BytesReceived != 1000*(13*60-1) {
		t.Fatalf("%+v", samples)
	}
}
