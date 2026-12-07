package proxy

import (
	"sync"
	"time"
)

// cooldown is a small circuit breaker for one local instance. After
// `threshold` consecutive failures the instance is skipped for `duration`;
// afterwards a single request probes it. Success closes the circuit, failure
// re-opens it. threshold 0 disables it.
type cooldown struct {
	threshold int
	duration  time.Duration
	now       func() time.Time
	onChange  func(open bool)

	mu        sync.Mutex
	failures  int
	openUntil time.Time
	probing   bool
}

func newCooldown(threshold int, duration time.Duration, onChange func(open bool)) *cooldown {
	if onChange == nil {
		onChange = func(bool) {}
	}
	return &cooldown{threshold: threshold, duration: duration, now: time.Now, onChange: onChange}
}

// allow reports whether a request may be sent now. While half-open it lets
// exactly one probe through.
func (c *cooldown) allow() bool {
	if c.threshold <= 0 {
		return true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.openUntil.IsZero() {
		return true
	}
	if c.now().Before(c.openUntil) || c.probing {
		return false
	}
	c.probing = true
	return true
}

// open reports whether the instance is currently being skipped.
func (c *cooldown) open() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.openUntil.IsZero()
}

func (c *cooldown) success() {
	if c.threshold <= 0 {
		return
	}
	c.mu.Lock()
	wasOpen := !c.openUntil.IsZero()
	c.failures, c.openUntil, c.probing = 0, time.Time{}, false
	c.mu.Unlock()
	if wasOpen {
		c.onChange(false)
	}
}

func (c *cooldown) failure() {
	if c.threshold <= 0 {
		return
	}
	c.mu.Lock()
	c.failures++
	opened := false
	switch {
	case c.probing:
		c.probing = false
		c.openUntil = c.now().Add(c.duration)
	case c.openUntil.IsZero() && c.failures >= c.threshold:
		c.openUntil = c.now().Add(c.duration)
		opened = true
	}
	c.mu.Unlock()
	if opened {
		c.onChange(true)
	}
}

// abort ends an attempt that neither succeeded nor failed (client went away),
// so a half-open probe slot is released.
func (c *cooldown) abort() {
	c.mu.Lock()
	c.probing = false
	c.mu.Unlock()
}
