package telemetry

import (
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	recentSamples = 180  // 3 min at 1 s
	minuteSamples = 1440 // 24 h, one sample a minute

	// An ended listener's series stays for the charts, within these bounds.
	maxEndedSeries = 24
	keepEnded      = 24 * time.Hour

	// MaxRangeSeries keeps a range's reply under the IPC's 1 MiB with every counter at its largest.
	MaxRangeSeries = 32
)

type Range string

const (
	RangeLive Range = "live" // 3 min, a sample every 2 s
	RangeHour Range = "hour" // 1 h, a sample a minute
	RangeDay  Range = "day"  // 24 h, a sample every 15 min
)

func (r Range) Valid() bool { return r == RangeLive || r == RangeHour || r == RangeDay }

// Meta names one listener's series: a listener is one start of an endpoint.
type Meta struct {
	ListenerID string `json:"listener_id"`
	EndpointID string `json:"endpoint_id"`
	ProfileID  string `json:"profile_id"`
	RuntimeID  string `json:"runtime_id,omitempty"`
	Protocol   string `json:"protocol"`
}

type ring struct {
	items []Sample
	start int
}

func (r *ring) push(s Sample, capacity int) {
	if len(r.items) < capacity {
		r.items = append(r.items, s)
		return
	}

	r.items[r.start] = s
	r.start = (r.start + 1) % capacity
}

// all returns the samples oldest first.
func (r *ring) all() []Sample {
	return append(append([]Sample{}, r.items[r.start:]...), r.items[:r.start]...)
}

func (r *ring) last(back int) (Sample, bool) {
	n := len(r.items)
	if back >= n {
		return Sample{}, false
	}

	return r.items[(r.start+n-1-back)%n], true
}

type series struct {
	meta       Meta
	startedAt  time.Time
	endedAt    *time.Time
	recent     ring
	minutes    ring
	lastMinute int64
}

// History keeps the samples of every listener this controller served, bounded in memory.
type History struct {
	mu     sync.Mutex
	series map[string]*series
	ended  Counters // the last counters of every series that ended, for the totals
	lastAt *time.Time
	ticks  uint64
}

func NewHistory() *History { return &History{series: map[string]*series{}} }

// Record adds one round of readings taken at at. A listener missing from the round has ended; a
// listener ID is never reused, so a restarted endpoint starts a new series.
func (h *History) Record(at time.Time, readings []Reading) {
	h.mu.Lock()
	defer h.mu.Unlock()

	seen := make(map[string]bool, len(readings))

	for _, reading := range readings {
		s := h.series[reading.ListenerID]
		if s == nil {
			s = &series{startedAt: at}
			h.series[reading.ListenerID] = s
		}

		if s.endedAt != nil {
			continue
		}

		seen[reading.ListenerID] = true
		s.meta = Meta{ListenerID: reading.ListenerID, EndpointID: reading.EndpointID, ProfileID: reading.ProfileID,
			RuntimeID: reading.RuntimeID, Protocol: reading.Protocol}

		sample := Sample{ListenerID: reading.ListenerID, SampledAt: at, Counters: reading.Counters}
		s.recent.push(sample, recentSamples)

		if minute := at.Unix() / 60; len(s.minutes.items) == 0 || minute != s.lastMinute {
			s.minutes.push(sample, minuteSamples)
			s.lastMinute = minute
		}
	}

	ended := []*series{}

	for id, s := range h.series {
		if s.endedAt == nil && !seen[id] {
			s.endedAt = &at

			if last, ok := s.recent.last(0); ok {
				h.ended.Accepted += last.Accepted
				h.ended.Failures += last.Failures
				h.ended.BytesSent += last.BytesSent
				h.ended.BytesReceived += last.BytesReceived
			}
		}

		if s.endedAt != nil {
			if at.Sub(*s.endedAt) > keepEnded {
				delete(h.series, id)
				continue
			}

			ended = append(ended, s)
		}
	}

	if len(ended) > maxEndedSeries {
		slices.SortFunc(ended, func(a, b *series) int { return a.endedAt.Compare(*b.endedAt) })

		for _, s := range ended[:len(ended)-maxEndedSeries] {
			delete(h.series, s.meta.ListenerID)
		}
	}

	h.lastAt = &at
	h.ticks++
}

// Current is a served listener's last sample, and its rate since the sample before.
type Current struct {
	Meta
	SampledAt time.Time `json:"sampled_at"`
	Counters

	Rate *Rate `json:"rate"`
}

// Totals are this controller's since it started: the counts of every listener it served, and the
// current rates and connections of those it serves now.
type Totals struct {
	ActiveConnections int64   `json:"active_connections"`
	Accepted          int64   `json:"accepted"`
	Failures          int64   `json:"failures"`
	BytesSent         int64   `json:"bytes_sent"`
	BytesReceived     int64   `json:"bytes_received"`
	Upload            float64 `json:"upload"`
	Download          float64 `json:"download"`
}

func (h *History) Current() (*time.Time, []Current, Totals) {
	h.mu.Lock()
	defer h.mu.Unlock()

	items := []Current{}
	totals := Totals{Accepted: h.ended.Accepted, Failures: h.ended.Failures, BytesSent: h.ended.BytesSent,
		BytesReceived: h.ended.BytesReceived}

	for _, s := range h.series {
		if s.endedAt != nil {
			continue
		}

		last, ok := s.recent.last(0)
		if !ok {
			continue
		}

		item := Current{Meta: s.meta, SampledAt: last.SampledAt, Counters: last.Counters}

		if previous, ok := s.recent.last(1); ok {
			if rate, ok := Between(previous, last); ok {
				item.Rate = &rate
				totals.Upload += rate.Upload
				totals.Download += rate.Download
			}
		}

		totals.ActiveConnections += last.ActiveConnections
		totals.Accepted += last.Accepted
		totals.Failures += last.Failures
		totals.BytesSent += last.BytesSent
		totals.BytesReceived += last.BytesReceived

		items = append(items, item)
	}

	slices.SortFunc(items, func(a, b Current) int { return strings.Compare(a.EndpointID, b.EndpointID) })

	return h.lastAt, items, totals
}

// Point is a sample within its series, which names the listener.
type Point struct {
	SampledAt time.Time `json:"sampled_at"`

	Counters
}

// SeriesView is one listener's samples in a range, oldest first.
type SeriesView struct {
	Meta

	StartedAt time.Time  `json:"started_at"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	Samples   []Point    `json:"samples"`
}

// Window is how far back a range reaches, and the spacing of its samples.
func (r Range) Window() (time.Duration, time.Duration) {
	switch r {
	case RangeHour:
		return time.Hour, time.Minute
	case RangeDay:
		return 24 * time.Hour, 15 * time.Minute
	default:
		return 3 * time.Minute, 2 * time.Second
	}
}

// Range returns the series with a sample in the range ending at now, at most MaxRangeSeries: the
// live ones first, newest first, then the most recently ended. omitted counts those left out. Each
// keeps its last sample too, so that a chart reaches the live counters.
func (h *History) Range(r Range, now time.Time) (out []SeriesView, omitted int) {
	window, step := r.Window()
	from := now.Add(-window)

	h.mu.Lock()
	defer h.mu.Unlock()

	out = []SeriesView{}

	for _, s := range h.series {
		source := s.minutes.all()
		if r == RangeLive {
			source = s.recent.all()
		}

		samples := []Point{}

		for _, sample := range source {
			if sample.SampledAt.Before(from) {
				continue
			}

			// Picked by wall-clock slot, so that every series keeps the same rounds.
			if slotted(r, sample.SampledAt, step) {
				samples = append(samples, Point{SampledAt: sample.SampledAt, Counters: sample.Counters})
			}
		}

		if last, ok := s.recent.last(0); ok && !last.SampledAt.Before(from) &&
			(len(samples) == 0 || !samples[len(samples)-1].SampledAt.Equal(last.SampledAt)) {
			samples = append(samples, Point{SampledAt: last.SampledAt, Counters: last.Counters})
		}

		if len(samples) == 0 {
			continue
		}

		out = append(out, SeriesView{Meta: s.meta, StartedAt: s.startedAt, EndedAt: s.endedAt, Samples: samples})
	}

	if len(out) > MaxRangeSeries {
		slices.SortFunc(out, func(a, b SeriesView) int {
			switch {
			case a.EndedAt == nil && b.EndedAt == nil:
				return b.StartedAt.Compare(a.StartedAt)
			case a.EndedAt == nil:
				return -1
			case b.EndedAt == nil:
				return 1
			default:
				return b.EndedAt.Compare(*a.EndedAt)
			}
		})

		omitted = len(out) - MaxRangeSeries
		out = out[:MaxRangeSeries]
	}

	slices.SortFunc(out, func(a, b SeriesView) int { return a.StartedAt.Compare(b.StartedAt) })

	return out, omitted
}

// slotted keeps a live sample every step seconds, and a day's minute sample every step minutes.
func slotted(r Range, at time.Time, step time.Duration) bool {
	switch r {
	case RangeLive:
		return at.Unix()%int64(step/time.Second) == 0
	case RangeDay:
		return (at.Unix()/60)%int64(step/time.Minute) == 0
	default:
		return true
	}
}

// Status is the collector's state for diagnostics.
type Status struct {
	LastSampledAt *time.Time `json:"last_sampled_at,omitempty"`
	Rounds        uint64     `json:"rounds"`
	LiveSeries    int        `json:"live_series"`
	EndedSeries   int        `json:"ended_series"`
}

func (h *History) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()

	status := Status{LastSampledAt: h.lastAt, Rounds: h.ticks}

	for _, s := range h.series {
		if s.endedAt == nil {
			status.LiveSeries++
		} else {
			status.EndedSeries++
		}
	}

	return status
}
