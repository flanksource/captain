package hook

import (
	"context"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/flanksource/captain/pkg/session/state"
)

// notifyPostTimeout bounds the report to captain serve. Lifecycle events
// tolerate a second because recon reconstructs what a down serve misses.
const notifyPostTimeout = time.Second

// Process is what a hook invocation sees of its own process.
type Process struct {
	Args        []string
	Stdin       io.Reader
	Stdout      io.Writer
	Stderr      io.Writer
	Environment map[string]string
	ParentPID   int
	Store       state.Store
	// WaitTimeout and PollInterval override the waiter's defaults (tests).
	WaitTimeout  time.Duration
	PollInterval time.Duration
}

// Run executes one hook invocation and returns its exit code. Notify hooks
// always exit 0: a hook failure must never block an agent turn. Their stdout is
// empty except on UserPromptSubmit and SessionStart, where queued inbox
// messages go out as additionalContext. Failures go to stderr, which Claude
// only shows in its debug log.
func Run(p Process) int {
	if len(p.Args) < 2 {
		fmt.Fprintf(p.Stderr, "usage: %s claude notify | codex notify <payload> [--url URL]\n", Binary)
		return 2
	}
	provider, command := p.Args[0], p.Args[1]
	flags := flag.NewFlagSet(provider+" "+command, flag.ContinueOnError)
	flags.SetOutput(p.Stderr)
	url := flags.String("url", "", "captain serve base URL")
	if err := flags.Parse(p.Args[2:]); err != nil {
		return 2
	}
	switch {
	case command == "notify" && (provider == "claude" || provider == "codex"):
		notify(p, provider, flags.Args(), *url)
		return 0
	case provider == "claude" && command == "statusline":
		statusLine(p, *url)
		return 0
	case provider == "claude" && command == "wait":
		return wait(p)
	default:
		fmt.Fprintf(p.Stderr, "%s: unknown hook %s %s\n", Binary, provider, command)
		return 2
	}
}

func notify(p Process, provider string, args []string, url string) {
	ev, err := readEvent(p, provider, args)
	if err != nil {
		fmt.Fprintf(p.Stderr, "%s %s notify: %v\n", Binary, provider, err)
		return
	}
	if pid, err := Record(p.Store, Invocation{Event: ev, Environment: p.Environment, ParentPID: p.ParentPID}); err != nil {
		fmt.Fprintf(p.Stderr, "%s %s notify: recording session state: %v\n", Binary, provider, err)
	} else {
		ev.PID = pid
	}
	if provider == "claude" {
		if err := injectPending(p.Store, ev, p.Stdout); err != nil {
			fmt.Fprintf(p.Stderr, "%s claude notify: delivering queued messages: %v\n", Binary, err)
		}
	}
	if url == "" {
		url = ServeURL()
	}
	ctx, cancel := context.WithTimeout(context.Background(), notifyPostTimeout)
	defer cancel()
	if err := Post(ctx, url, ev); err != nil {
		// Degraded by design: serve is down or slow. The state file still has
		// the event; startup and daily recon converge the session DB.
		fmt.Fprintf(p.Stderr, "%s %s notify: %v\n", Binary, provider, err)
	}
}

// statusLinePostTimeout is short because Claude cancels slow status-line
// commands; a missed estimate is retried on Claude's next refresh.
const statusLinePostTimeout = 10 * time.Millisecond

// statusLine passes Claude's status-line payload through byte-for-byte, so a
// user's own status-line command composed after it renders unchanged, and
// records the cumulative cost estimate it carries.
func statusLine(p Process, url string) {
	data, err := io.ReadAll(p.Stdin)
	if err != nil {
		fmt.Fprintf(p.Stderr, "%s claude statusline: reading stdin: %v\n", Binary, err)
		return
	}
	if _, err := p.Stdout.Write(data); err != nil {
		fmt.Fprintf(p.Stderr, "%s claude statusline: forwarding stdin: %v\n", Binary, err)
	}
	ev, err := ParseClaudeStatusLine(data)
	if err != nil {
		fmt.Fprintf(p.Stderr, "%s claude statusline: %v\n", Binary, err)
		return
	}
	if _, err := p.Store.Update(ev.SessionID, func(s *state.State) error {
		s.Stats = &state.Stats{CostUSD: *ev.ClaudeCLICostUSD, At: time.Now()}
		return nil
	}); err != nil {
		fmt.Fprintf(p.Stderr, "%s claude statusline: recording session state: %v\n", Binary, err)
	}
	if url == "" {
		url = ServeURL()
	}
	ctx, cancel := context.WithTimeout(context.Background(), statusLinePostTimeout)
	defer cancel()
	_ = Post(ctx, url, ev)
}

func readEvent(p Process, provider string, args []string) (Event, error) {
	if provider == "codex" {
		return ParseCodexNotify(args)
	}
	data, err := io.ReadAll(p.Stdin)
	if err != nil {
		return Event{}, fmt.Errorf("reading stdin: %w", err)
	}
	return ParseClaude(data)
}
