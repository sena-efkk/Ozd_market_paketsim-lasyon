// Package sim runs the discrete-time world: clock, demand, courier movement.
package sim

import (
	"sync"
	"time"

	"marketpaket/internal/domain"
)

// Clock reports the current time.
//
// Nothing in this system calls time.Now() directly. Every component takes a
// Clock, which is what makes a scenario replayable at 1x or 600x and byte-identical
// across runs. Retrofitting this is close to impossible; taking it as a rule from
// the start costs nothing.
type Clock interface {
	Now() time.Time
}

// Virtual is a manually advanced clock. Safe for concurrent use: the simulation
// loop advances it while HTTP and WebSocket handlers read it.
type Virtual struct {
	mu   sync.RWMutex
	now  time.Time
	step time.Duration
}

// NewVirtual returns a clock at start that advances by step per tick.
func NewVirtual(start time.Time, step time.Duration) *Virtual {
	if step <= 0 {
		panic("sim: clock step must be positive")
	}
	return &Virtual{now: start, step: step}
}

func (c *Virtual) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

// Step is the tick size.
func (c *Virtual) Step() time.Duration {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.step
}

// Tick advances one step and returns the new time.
func (c *Virtual) Tick() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(c.step)
	return c.now
}

// AdvanceBy moves the clock forward by d. Time never runs backwards.
func (c *Virtual) AdvanceBy(d time.Duration) time.Time {
	if d < 0 {
		panic("sim: cannot advance clock backwards")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	return c.now
}

// Wall is the production clock.
type Wall struct{}

func (Wall) Now() time.Time { return time.Now().In(domain.TR) }
