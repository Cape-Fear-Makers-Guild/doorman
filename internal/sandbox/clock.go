// Copyright (C) 2026 Cape Fear Makers Guild
// SPDX-License-Identifier: AGPL-3.0-or-later

package sandbox

import (
	"sync"
	"time"
)

// Clock is the sandbox's fake clock: wall-clock time shifted by an offset the
// /sandbox page can move forward (to let paid-through dates pass, or reach the
// "ending soon" window) or reset. It keeps ticking in real time, so pass
// durations and "x minutes ago" still read naturally.
type Clock struct {
	mu     sync.Mutex
	offset time.Duration
	start  time.Duration // the scenario's starting offset, for Reset
}

// NewClock returns a clock reading start (zero = the real time now).
func NewClock(start time.Time) *Clock {
	c := &Clock{}
	if !start.IsZero() {
		c.offset = time.Until(start)
	}
	c.start = c.offset
	return c
}

// Now is the sandbox's current time.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

// Advance moves the clock forward by d (backward if d is negative).
func (c *Clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

// Reset returns the clock to where the scenario started it.
func (c *Clock) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset = c.start
}

// Offset is how far the clock is from real time.
func (c *Clock) Offset() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.offset
}
