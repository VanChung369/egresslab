package telemetry

import (
	"context"
	"time"
)

type Source func() (time.Time, []Reading)

type Collector struct {
	source   Source
	interval time.Duration
	history  *History
}

func NewCollector(source Source, interval time.Duration) *Collector {
	return &Collector{source: source, interval: interval, history: NewHistory()}
}

func (c *Collector) History() *History { return c.history }

// Run waits a full interval after each round: a round delayed by the registry lock, then followed at
// once, would divide a burst by almost no time.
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
