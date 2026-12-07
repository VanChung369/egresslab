package agent

import "time"

type routeProbeClock struct {
	source    managedProbeClock
	startedAt time.Time
	startMono time.Duration
	lastWall  time.Time
	lastMono  time.Duration
	err       error
}

func newRouteProbeClock(source managedProbeClock) *routeProbeClock {
	if source == nil {
		source = systemManagedProbeClock()
	}
	wall, mono := source()
	return &routeProbeClock{source: source, startedAt: wall, startMono: mono, lastWall: wall, lastMono: mono}
}

func (c *routeProbeClock) read() (time.Time, time.Duration) {
	wall, mono := c.source()
	if mono < c.lastMono || wall.Before(c.lastWall) ||
		managedClockStep(c.startedAt, c.startMono, wall, mono) != nil ||
		managedClockStep(c.lastWall, c.lastMono, wall, mono) != nil {
		c.err = ErrManagedClockStepped
	}
	c.lastWall, c.lastMono = wall, mono
	return wall, mono
}

func (c *routeProbeClock) stamp() (time.Time, error) {
	wall, _ := c.read()
	if c.err != nil {
		return time.Time{}, c.err
	}
	return wall, nil
}
