package desktop

import (
	"net/http"
	"strconv"
	"time"

	"github.com/VanChung369/egresslab/services/controller/internal/desktop/telemetry"
)

// observability is what the overview, topology, traffic, address and log screens read. No route
// calls a helper: they answer from memory and the endpoint store, as endpoint-status does. The IPC
// serves one request at a time, and one that outlives the supervisor's 15 s restarts the controller
// with its listeners.
type observability struct {
	events    *eventLog
	ips       *ipHistory
	collector *telemetry.Collector
	startedAt time.Time
	interval  time.Duration
}

// MetricsView is each served listener's last sample, taken at SampledAt.
type MetricsView struct {
	SampledAt *time.Time          `json:"sampled_at,omitempty"`
	Items     []telemetry.Current `json:"items"`
	Totals    telemetry.Totals    `json:"totals"`
}

type MetricsHistoryView struct {
	Range       telemetry.Range        `json:"range"`
	WindowS     int64                  `json:"window_s"`
	ResolutionS int64                  `json:"resolution_s"`
	SampledAt   *time.Time             `json:"sampled_at,omitempty"`
	Omitted     int                    `json:"omitted"` // series left out past telemetry.MaxRangeSeries
	Series      []telemetry.SeriesView `json:"series"`
}

func (o *observability) history() *telemetry.History {
	if o == nil || o.collector == nil {
		return telemetry.NewHistory()
	}

	return o.collector.History()
}

func (o *observability) log() *eventLog {
	if o == nil || o.events == nil {
		return newEventLog(time.Now)
	}

	return o.events
}

func (o *observability) addresses() *ipHistory {
	if o == nil || o.ips == nil {
		return &ipHistory{}
	}

	return o.ips
}

func (o *observability) routes(mux *http.ServeMux, manager *Manager, observer *runtimeObserver, endpoints endpointAccess) {
	mux.HandleFunc("GET /api/v1/metrics", func(w http.ResponseWriter, r *http.Request) {
		at, items, totals := o.history().Current()
		respond(w, http.StatusOK, MetricsView{SampledAt: at, Items: items, Totals: totals})
	})

	mux.HandleFunc("GET /api/v1/metrics/history", func(w http.ResponseWriter, r *http.Request) {
		span := telemetry.RangeLive
		if raw := r.URL.Query().Get("range"); raw != "" {
			span = telemetry.Range(raw)
		}

		if !span.Valid() {
			fail(w, errInvalidRequest)
			return
		}

		history := o.history()
		window, step := span.Window()
		at := history.Status().LastSampledAt

		now := time.Now().UTC()
		if at != nil {
			now = *at
		}

		series, omitted := history.Range(span, now)
		respond(w, http.StatusOK, MetricsHistoryView{Range: span, WindowS: int64(window / time.Second),
			ResolutionS: int64(step / time.Second), SampledAt: at, Omitted: omitted, Series: series})
	})

	mux.HandleFunc("GET /api/v1/events", func(w http.ResponseWriter, r *http.Request) {
		var after uint64

		if raw := r.URL.Query().Get("after"); raw != "" {
			parsed, err := strconv.ParseUint(raw, 10, 64)
			if err != nil {
				fail(w, errInvalidRequest)
				return
			}

			after = parsed
		}

		respond(w, http.StatusOK, o.log().since(after))
	})

	mux.HandleFunc("GET /api/v1/dashboard", func(w http.ResponseWriter, r *http.Request) {
		snapshot := manager.Snapshot()
		at, _, totals := o.history().Current()

		respond(w, http.StatusOK, dashboardView(endpoints.profileNames(), endpoints.view(snapshot), snapshot, observer.Snapshot(),
			at, totals, o.log().recent(7)))
	})

	mux.HandleFunc("GET /api/v1/topology", func(w http.ResponseWriter, r *http.Request) {
		snapshot := manager.Snapshot()
		respond(w, http.StatusOK, topologyView(endpoints.profileNames(), endpoints.view(snapshot), snapshot, observer.Snapshot()))
	})

	mux.HandleFunc("GET /api/v1/ip-status", func(w http.ResponseWriter, r *http.Request) {
		snapshot := manager.Snapshot()
		respond(w, http.StatusOK, ipStatusView(snapshot, endpoints.view(snapshot), o.addresses().list()))
	})

	mux.HandleFunc("GET /api/v1/diagnostics", func(w http.ResponseWriter, r *http.Request) {
		view := DiagnosticsView{
			Controller: controllerDiagnostics(time.Time{}),
			Runtimes:   observer.Snapshot(),
			Routes:     routeDiagnostics(manager.Snapshot()),
			Operations: manager.diagnostics(),
			Endpoints:  endpoints.registry.diagnostics(),
			Collector:  CollectorDiagnostics{Status: o.history().Status()},
			Events:     o.log().status(),
			IPHistory:  len(o.addresses().list()),
		}

		if o != nil {
			view.Controller.StartedAt = o.startedAt
			view.Collector.IntervalMS = o.interval.Milliseconds()
		}

		respond(w, http.StatusOK, view)
	})
}
