package hook

import (
	"fmt"
	"io"
	"os"
	"time"

	"github.com/flanksource/captain/pkg/session/state"
)

const (
	// WaitTimeout is the asyncRewake hook's settings.json timeout. The waiter
	// gives up a minute before it so it can disarm itself instead of being
	// killed; captain then pushes over the messaging socket or the next prompt
	// pulls the inbox.
	WaitTimeout       = 86400
	waitDisarmMargin  = time.Minute
	waitPollInterval  = 500 * time.Millisecond
	waitRewakeCode    = 2
	waitSupersededLog = "superseded by a newer waiter"
)

// wait is the asyncRewake hook that wakes an idle agent when a message lands
// in its inbox: it claims the queued messages, writes them to stderr and exits
// 2, which Claude Code delivers to the model. It exits 0 when a newer waiter
// takes over, when the agent exits, or before its timeout.
func wait(p Process) int {
	data, err := io.ReadAll(p.Stdin)
	if err != nil {
		fmt.Fprintf(p.Stderr, "%s claude wait: reading stdin: %v\n", Binary, err)
		return 0
	}
	ev, err := ParseClaude(data)
	if err != nil {
		fmt.Fprintf(p.Stderr, "%s claude wait: %v\n", Binary, err)
		return 0
	}
	inv := Invocation{Event: ev, Environment: p.Environment, ParentPID: p.ParentPID}
	agentPID, err := inv.AgentPID()
	if err != nil {
		fmt.Fprintf(p.Stderr, "%s claude wait: %v\n", Binary, err)
		return 0
	}
	agent, err := state.CurrentProcess(agentPID)
	if err != nil {
		fmt.Fprintf(p.Stderr, "%s claude wait: agent process: %v\n", Binary, err)
		return 0
	}
	self := os.Getpid()
	timeout, interval := p.WaitTimeout, p.PollInterval
	if timeout == 0 {
		timeout = WaitTimeout*time.Second - waitDisarmMargin
	}
	if interval == 0 {
		interval = waitPollInterval
	}
	deadline := time.Now().Add(timeout)
	if _, err := p.Store.Update(ev.SessionID, func(s *state.State) error {
		s.Waiter = &state.Waiter{PID: self, ArmedAt: time.Now(), ExpiresAt: deadline}
		return nil
	}); err != nil {
		fmt.Fprintf(p.Stderr, "%s claude wait: arming: %v\n", Binary, err)
		return 0
	}
	defer disarm(p, ev.SessionID, self)

	for {
		current, err := p.Store.Load(ev.SessionID)
		if err != nil {
			fmt.Fprintf(p.Stderr, "%s claude wait: %v\n", Binary, err)
			return 0
		}
		if current.Waiter == nil || current.Waiter.PID != self {
			fmt.Fprintf(p.Stderr, "%s claude wait: %s\n", Binary, waitSupersededLog)
			return 0
		}
		if !state.Live(agent) {
			return 0
		}
		claimed, err := p.Store.ClaimPending(ev.SessionID, state.ChannelWaiter)
		if err != nil {
			fmt.Fprintf(p.Stderr, "%s claude wait: %v\n", Binary, err)
			return 0
		}
		if len(claimed) > 0 {
			if claimed, err = fitOutput(p.Store, ev.SessionID, claimed); err != nil {
				fmt.Fprintf(p.Stderr, "%s claude wait: returning overflow to the inbox: %v\n", Binary, err)
			}
			fmt.Fprint(p.Stderr, FormatMessages(claimed))
			if err := markRead(p.Store, ev.SessionID, claimed); err != nil {
				fmt.Fprintf(p.Stderr, "\n%s claude wait: recording receipt: %v\n", Binary, err)
			}
			return waitRewakeCode
		}
		if !time.Now().Before(deadline) {
			return 0
		}
		time.Sleep(interval)
	}
}

// disarm clears the waiter record if it is still this process's, so captain
// stops counting on a wake path that has gone.
func disarm(p Process, sessionID string, self int) {
	if _, err := p.Store.Update(sessionID, func(s *state.State) error {
		if s.Waiter != nil && s.Waiter.PID == self {
			s.Waiter = nil
		}
		return nil
	}); err != nil {
		fmt.Fprintf(p.Stderr, "%s claude wait: disarming: %v\n", Binary, err)
	}
}
