// Package resilience provides retry and circuit breaking: a fault-tolerance base for unstable RPCs
// (requirement: retry policy + circuit breaker to avoid amplifying node failures).
package resilience

import (
	"time"
)

// Do retries with exponential backoff: stops as soon as fn returns nil; attempts is the
// total number of tries (including the first). baseDelay is the wait before the first
// retry; each subsequent wait doubles.
func Do(attempts int, baseDelay time.Duration, fn func() error) error {
	if attempts < 1 {
		attempts = 1
	}
	var err error
	for i := 0; i < attempts; i++ {
		if err = fn(); err == nil {
			return nil
		}
		if i < attempts-1 {
			time.Sleep(baseDelay << uint(i)) // 200ms, 400ms, 800ms...
		}
	}
	return err
}

// Circuit breaker states
const (
	StateClosed   = "CLOSED"    // normal, requests pass through
	StateOpen     = "OPEN"      // circuit open (requests rejected)
	StateHalfOpen = "HALF_OPEN" // half-open (allows one probe request)
)

// Circuit is a simple circuit breaker: opens after consecutive failures reach the threshold,
// moves to half-open after the cooldown expires and allows a single probe;
// a successful probe closes it, a failed one reopens it. Suitable for periodic external
// calls such as block polling.
type Circuit struct {
	failThreshold int           // consecutive failure threshold
	cooldown      time.Duration // cooldown after opening
	state         string
	fails         int
	openedAt      time.Time
}

// NewCircuit constructs a circuit breaker.
func NewCircuit(failThreshold int, cooldown time.Duration) *Circuit {
	if failThreshold < 1 {
		failThreshold = 5
	}
	return &Circuit{failThreshold: failThreshold, cooldown: cooldown, state: StateClosed}
}

// State returns the current state.
func (c *Circuit) State() string { return c.state }

// Fails returns the current consecutive failure count (for observability).
func (c *Circuit) Fails() int { return c.fails }

// Allow reports whether this call may proceed (OPEN before cooldown expires → reject;
// cooldown elapsed → half-open and allow a probe).
func (c *Circuit) Allow() bool {
	switch c.state {
	case StateOpen:
		if time.Since(c.openedAt) >= c.cooldown {
			c.state = StateHalfOpen
			return true
		}
		return false
	default: // CLOSED / HALF_OPEN
		return true
	}
}

// Record reports one call outcome: a success closes and resets the counter;
// failures increment the counter and open the circuit once the threshold is reached.
func (c *Circuit) Record(ok bool) {
	if ok {
		c.fails = 0
		c.state = StateClosed
		return
	}
	c.fails++
	if c.state == StateHalfOpen || c.fails >= c.failThreshold {
		c.state = StateOpen
		c.openedAt = time.Now()
	}
}
