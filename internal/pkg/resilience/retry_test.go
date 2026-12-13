package resilience

import (
	"errors"
	"testing"
	"time"
)

// TestDoRetryUntilSuccess fails twice then succeeds on the third call: should return nil and run exactly 3 times
func TestDoRetryUntilSuccess(t *testing.T) {
	calls := 0
	err := Do(3, time.Millisecond, func() error {
		calls++
		if calls < 3 {
			return errors.New("rpc timeout")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("should succeed after retries: %v", err)
	}
	if calls != 3 {
		t.Fatalf("expected 3 calls, got %d", calls)
	}
}

// TestDoAllFail all calls fail: returns the last error
func TestDoAllFail(t *testing.T) {
	calls := 0
	err := Do(3, time.Millisecond, func() error {
		calls++
		return errors.New("down")
	})
	if err == nil {
		t.Fatal("should return an error when all calls fail")
	}
	if calls != 3 {
		t.Fatalf("expected 3 calls, got %d", calls)
	}
}

// TestCircuitOpenAndRecover circuit breaker state machine: opens after consecutive failures → half-open after cooldown → closes after a successful probe
func TestCircuitOpenAndRecover(t *testing.T) {
	c := NewCircuit(3, 20*time.Millisecond)

	// below threshold: still allowed
	for i := 0; i < 2; i++ {
		if !c.Allow() {
			t.Fatal("should allow calls in CLOSED state")
		}
		c.Record(false)
	}
	if c.State() != StateClosed {
		t.Fatalf("2 failures should not open the circuit, state=%s", c.State())
	}
	// 3rd failure: open
	c.Record(false)
	if c.State() != StateOpen {
		t.Fatalf("3 failures should open the circuit, state=%s", c.State())
	}
	if c.Allow() {
		t.Fatal("should reject when OPEN and cooldown has not elapsed")
	}
	// cooldown elapsed: half-open allows a probe; a success closes it
	time.Sleep(25 * time.Millisecond)
	if !c.Allow() {
		t.Fatal("should enter half-open and allow after cooldown")
	}
	if c.State() != StateHalfOpen {
		t.Fatalf("expected HALF_OPEN, state=%s", c.State())
	}
	c.Record(true)
	if c.State() != StateClosed {
		t.Fatalf("a successful probe should close the circuit, state=%s", c.State())
	}
	// failure counter resets after success: reopening requires accumulating again
	c.Record(false)
	if c.State() != StateClosed {
		t.Fatal("a single failure should not immediately reopen after closing")
	}
}

// TestCircuitHalfOpenFailAgain failed half-open probe: reopens
func TestCircuitHalfOpenFailAgain(t *testing.T) {
	c := NewCircuit(1, 10*time.Millisecond)
	c.Record(false) // threshold 1: opens immediately
	time.Sleep(15 * time.Millisecond)
	if !c.Allow() {
		t.Fatal("should allow a probe after cooldown")
	}
	c.Record(false) // probe failed → reopen
	if c.State() != StateOpen {
		t.Fatalf("a failed half-open probe should reopen, state=%s", c.State())
	}
}
