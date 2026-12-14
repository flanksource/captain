package state

import (
	"errors"
	"syscall"
	"time"
)

// CurrentProcess describes pid with the start time Live compares against.
func CurrentProcess(pid int) (Process, error) {
	started, err := processStartTime(pid)
	if err != nil {
		return Process{}, err
	}
	return Process{PID: pid, StartedAt: started.UTC()}, nil
}

// Armed reports whether the waiter is still running and inside its deadline,
// so a message left queued will wake the agent without a push.
func (w *Waiter) Armed(now time.Time) bool {
	if w == nil || w.PID <= 0 || !now.Before(w.ExpiresAt) {
		return false
	}
	err := syscall.Kill(w.PID, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}

// Live reports whether the recorded process is still the one running under its
// PID: it exists and started when it did when it was recorded. A PID since
// reused by another process fails the start-time check.
func Live(p Process) bool {
	if p.PID <= 0 || p.StartedAt.IsZero() {
		return false
	}
	if err := syscall.Kill(p.PID, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	started, err := processStartTime(p.PID)
	if err != nil {
		return false
	}
	return started.Truncate(time.Second).Equal(p.StartedAt.Truncate(time.Second))
}
