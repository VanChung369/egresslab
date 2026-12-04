package telemetry

import (
	"context"
	"time"
)

// Source reads every served listener's counters, and the time it read them.
type Source func() (time.Time, []Reading)

// Collector samples Source once per interval into its History.
type Collector struct {
	source   Source
	interval time.Duration
	history  *History
}

func NewCollector(source Source, interval time.Duration) *Collector {
	return &Collector{source: source, interval: interval, history: NewHistory()}
}

func (c *Collector) History() *History { return c.history }

// Run samples until ctx ends, an interval after each round ends: a round the source delays (a
// registry lock held for a deletion) is never followed at once, which would divide a burst by
// almost no time.
func (c *Collector) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}

		c.Sample()
		timer.Reset(c.interval)
	}
}

func (c *Collector) Sample() {
	at, readings := c.source()
	c.history.Record(at, readings)
}
