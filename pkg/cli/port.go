package cli

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"

	clickyprocess "github.com/flanksource/clicky/process"
	gops "github.com/shirou/gopsutil/v4/process"
)

type PortKillOptions struct {
	// Port is text because clicky fills a positional argument only into a string.
	Port string `args:"true" help:"TCP port number to kill" required:"true"`
}

type PortKillResult struct {
	Port    int    `json:"port"`
	PID     int    `json:"pid"`
	Process string `json:"process"`
	Killed  bool   `json:"killed"`
}

var (
	findListeners = clickyprocess.Listeners
	killPID       = syscall.Kill
)

// portReleaseWait is how long a killed process has to give its port up.
var portReleaseWait = 300 * time.Millisecond

func RunPortKill(ctx context.Context, opts PortKillOptions) (any, error) {
	port, err := strconv.Atoi(opts.Port)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("port %q is not a TCP port number from 1 to 65535", opts.Port)
	}
	listener, err := listenerOn(ctx, port)
	if err != nil {
		return nil, err
	}
	pid, command := listener.PID, processCommand(ctx, listener)
	fmt.Fprintf(os.Stderr, "Port %d: PID %d (%s)\n", port, pid, command)

	if err := killPID(pid, syscall.SIGKILL); err != nil {
		return nil, fmt.Errorf("failed to kill PID %d: %w", pid, err)
	}

	time.Sleep(portReleaseWait)

	after, err := findListeners(ctx, port)
	if err != nil {
		return nil, fmt.Errorf("killed PID %d, but cannot tell whether port %d is free: %w", pid, port, err)
	}
	if len(after.Holders) > 0 {
		return nil, fmt.Errorf("killed PID %d, but port %d is still bound by PID %d", pid, port, after.Holders[0].Process.PID)
	}

	fmt.Fprintf(os.Stderr, "Killed successfully — port %d is free\n", port)
	return PortKillResult{Port: port, PID: pid, Process: command, Killed: true}, nil
}

// listenerOn is the process confirmed to be listening on a TCP port. When there
// is none, the error says whether some process could not be inspected, since
// one of those may be the listener.
func listenerOn(ctx context.Context, port int) (clickyprocess.Process, error) {
	found, err := findListeners(ctx, port)
	if err != nil {
		return clickyprocess.Process{}, fmt.Errorf("find the process on port %d: %w", port, err)
	}
	if len(found.Holders) > 0 {
		return found.Holders[0].Process, nil
	}
	if hidden := len(found.Unreadable); hidden > 0 {
		return clickyprocess.Process{}, fmt.Errorf("none of your processes listens on port %d; %d processes of other users could not be checked: retry with sudo to include them", port, hidden)
	}
	return clickyprocess.Process{}, fmt.Errorf("no process found on port %d", port)
}

// processCommand is the command line item runs, or its short name when that
// cannot be read.
func processCommand(ctx context.Context, item clickyprocess.Process) string {
	command, err := (&gops.Process{Pid: int32(item.PID)}).CmdlineWithContext(ctx)
	if err != nil || command == "" {
		return item.Name
	}
	return command
}
