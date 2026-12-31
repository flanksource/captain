// Package runclock bounds a run by the time it works, not the time it waits on
// a person: a deadline that stops counting while a question is open.
package runclock

import (
	"context"
	"sync"
	"time"
)

type clockKey struct{}

// clock is a context that ends with context.DeadlineExceeded once it has run
// for its allowance, pauses excluded.
type clock struct {
	context.Context
	done chan struct{}

	mu        sync.Mutex
	err       error
	timer     *time.Timer
	remaining time.Duration
	resumed   time.Time
	pauses    int
}

// WithTimeout is context.WithTimeout on a deadline Pause can hold back.
func WithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	c := &clock{Context: parent, done: make(chan struct{}), remaining: timeout, resumed: time.Now()}
	c.mu.Lock()
	c.timer = time.AfterFunc(timeout, c.expire)
	c.mu.Unlock()
	stop := context.AfterFunc(parent, func() { c.end(parent.Err()) })
	return c, func() {
		stop()
		c.end(context.Canceled)
	}
}

// Pause holds back every deadline ctx was given by WithTimeout until resume is
// called. Overlapping pauses count as one.
func Pause(ctx context.Context) (resume func()) {
	var paused []*clock
	for {
		c, ok := ctx.Value(clockKey{}).(*clock)
		if !ok {
			break
		}
		c.pause()
		paused = append(paused, c)
		ctx = c.Context
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			for _, c := range paused {
				c.resume()
			}
		})
	}
}

func (c *clock) Done() <-chan struct{} { return c.done }

func (c *clock) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Deadline is when the clock ends if nothing pauses it again, or its parent's
// deadline when that is sooner.
func (c *clock) Deadline() (time.Time, bool) {
	c.mu.Lock()
	from := c.resumed
	if c.pauses > 0 {
		from = time.Now()
	}
	deadline := from.Add(c.remaining)
	c.mu.Unlock()
	if outer, ok := c.Context.Deadline(); ok && outer.Before(deadline) {
		return outer, true
	}
	return deadline, true
}

func (c *clock) Value(key any) any {
	if key == (clockKey{}) {
		return c
	}
	return c.Context.Value(key)
}

func (c *clock) pause() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pauses++
	if c.pauses == 1 {
		c.timer.Stop()
		c.remaining = max(c.remaining-time.Since(c.resumed), 0)
	}
}

func (c *clock) resume() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pauses--
	if c.pauses == 0 && c.err == nil {
		c.resumed = time.Now()
		c.timer = time.AfterFunc(c.remaining, c.expire)
	}
}

// expire ends the clock unless a pause began as its timer fired.
func (c *clock) expire() {
	c.mu.Lock()
	if c.pauses == 0 {
		c.endLocked(context.DeadlineExceeded)
	}
	c.mu.Unlock()
}

func (c *clock) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endLocked(err)
}

func (c *clock) endLocked(err error) {
	if c.err != nil {
		return
	}
	c.err = err
	c.timer.Stop()
	close(c.done)
}
