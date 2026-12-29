package aichat

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/mark3labs/mcp-go/client/transport"
)

// Own the process so stderr stays open through EOF and Wait. The SDK's
// subprocess transport closes its stderr reader before the child exits.
type mcpProcess struct {
	*transport.Stdio
	closeProcess func() error
}

func startMCPProcess(parent context.Context, server MCPServer) (*mcpProcess, error) {
	ctx, cancel := context.WithCancel(parent)
	cmd := exec.CommandContext(ctx, server.Command, server.Args...)
	cmd.Env = append(os.Environ(), server.Env...)
	cmd.Stderr = os.Stderr
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 3 * time.Second
	stdin, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, errors.Join(err, stdin.Close())
	}
	if err = cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	channel := transport.NewIO(stdout, stdin, nil)
	return &mcpProcess{Stdio: channel, closeProcess: sync.OnceValue(func() error {
		defer cancel()
		// First send EOF. Give the server time to flush before terminating it.
		err := channel.Close()
		timer := time.AfterFunc(2*time.Second, cancel)
		defer timer.Stop()
		waitErr := cmd.Wait()
		// CommandContext reports cancellation even when SIGTERM was handled cleanly.
		if errors.Is(waitErr, context.Canceled) && parent.Err() == nil && cmd.ProcessState.Success() {
			waitErr = nil
		}
		return errors.Join(err, waitErr)
	})}, nil
}

func (p *mcpProcess) Close() error { return p.closeProcess() }
