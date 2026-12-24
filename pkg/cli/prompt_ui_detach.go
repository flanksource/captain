package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/clicky/rpc"
)

// promptUIChildEnv marks the background process of `prompt run --ui --detach`:
// it reads its promptUIHandoff from fd 3 and writes a promptUIReady to fd 4.
const (
	promptUIChildEnv  = "CAPTAIN_PROMPT_UI_CHILD"
	promptUIStartWait = time.Minute
)

type promptUIHandoff struct {
	Seed       PromptUISeed `json:"seed"`
	PromptDirs []string     `json:"promptDirs,omitempty"`
}

type promptUIReady struct {
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}

func isPromptUIChild() bool { return os.Getenv(promptUIChildEnv) != "" }

// startDetached starts this same command in a session of its own and returns
// once its server is up.
func (ui *promptUI) startDetached(ctx context.Context, handoff promptUIHandoff) (PromptRunResult, error) {
	handoff.Seed.ExitMode = "detached"
	seed, err := json.Marshal(handoff)
	if err != nil {
		return PromptRunResult{}, err
	}
	executable, err := os.Executable()
	if err != nil {
		return PromptRunResult{}, err
	}
	logFile, err := createPromptUILog()
	if err != nil {
		return PromptRunResult{}, err
	}
	defer logFile.Close()
	seedRead, seedWrite, err := os.Pipe()
	if err != nil {
		return PromptRunResult{}, err
	}
	defer seedWrite.Close()
	readyRead, readyWrite, err := os.Pipe()
	if err != nil {
		return PromptRunResult{}, errors.Join(err, seedRead.Close())
	}
	defer readyRead.Close()

	cmd := exec.Command(executable, os.Args[1:]...)
	cmd.Env = append(os.Environ(), promptUIChildEnv+"=1")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.ExtraFiles = []*os.File{seedRead, readyWrite}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	err = cmd.Start()
	if closeErr := errors.Join(seedRead.Close(), readyWrite.Close()); err != nil || closeErr != nil {
		return PromptRunResult{}, errors.Join(err, closeErr)
	}
	ready, err := exchangeHandoff(ctx, seedWrite, readyRead, seed)
	if err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return PromptRunResult{}, fmt.Errorf("start the prompt UI: %w%s", err, logTail(logFile.Name()))
	}
	pid := cmd.Process.Pid
	if err := cmd.Process.Release(); err != nil {
		return PromptRunResult{}, err
	}
	fmt.Fprintf(ui.stderr, "Stop it with: kill %d\n", pid)
	if err := rpc.OpenBrowser(ready.URL); err != nil {
		fmt.Fprintf(ui.stderr, "failed to open browser: %v\n", err)
	}
	return PromptRunResult{Status: "serving", URL: ready.URL, PID: pid, LogFile: logFile.Name()}, nil
}

// exchangeHandoff sends the seed and waits for the child to say it is serving.
func exchangeHandoff(ctx context.Context, seedWrite, readyRead *os.File, seed []byte) (promptUIReady, error) {
	deadline := time.Now().Add(promptUIStartWait)
	if err := errors.Join(seedWrite.SetWriteDeadline(deadline), readyRead.SetReadDeadline(deadline)); err != nil {
		return promptUIReady{}, err
	}
	stop := context.AfterFunc(ctx, func() { _ = readyRead.SetReadDeadline(time.Now()) })
	defer stop()
	_, writeErr := seedWrite.Write(seed)
	writeErr = errors.Join(writeErr, seedWrite.Close())
	var ready promptUIReady
	if err := json.NewDecoder(readyRead).Decode(&ready); err != nil {
		return promptUIReady{}, errors.Join(ctx.Err(), writeErr, fmt.Errorf("the background process did not report an address: %w", err))
	}
	if ready.Error != "" {
		return promptUIReady{}, errors.New(ready.Error)
	}
	return ready, nil
}

// serveDetached is the background process: it serves until it is idle or killed.
func (ui *promptUI) serveDetached(ctx context.Context) error {
	// Neither fd may leak into the agents this server starts.
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	seedFile, readyFile := os.NewFile(3, "prompt-ui-seed"), os.NewFile(4, "prompt-ui-ready")
	if err := os.Unsetenv(promptUIChildEnv); err != nil {
		return err
	}
	var handoff promptUIHandoff
	err := json.NewDecoder(seedFile).Decode(&handoff)
	if err = errors.Join(err, seedFile.Close()); err != nil {
		return fmt.Errorf("read the prompt UI handoff: %w", err)
	}
	reported := false
	report := func(ready promptUIReady) {
		if reported {
			return
		}
		reported = true
		if err := errors.Join(json.NewEncoder(readyFile).Encode(ready), readyFile.Close()); err != nil {
			log.Errorf("report the prompt UI address: %v", err)
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	server := &promptUIServer{seed: handoff.Seed, lastSeen: time.Now(), listening: func(url string) { report(promptUIReady{URL: url}) }}
	go server.stopWhenIdle(ctx, cancel)
	err = ui.serve(ctx, server, handoff.PromptDirs, false)
	if err != nil {
		report(promptUIReady{Error: err.Error()})
	}
	return err
}

func (s *promptUIServer) stopWhenIdle(ctx context.Context, stop context.CancelFunc) {
	started := time.Now()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if s.idle(now, started, len(promptRuns.live())) {
				log.Infof("prompt UI idle; stopping")
				stop()
				return
			}
		}
	}
}

// createPromptUILog keeps the log out of the checkout, where it would show up as
// one of the run's changes.
func createPromptUILog() (*os.File, error) {
	home, err := captainconfig.Home()
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(home, "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, "prompt-ui-"+time.Now().Format("20060102-150405")+"-*.log")
}

func logTail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "\n(could not read the log " + path + ": " + err.Error() + ")"
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > 10 {
		lines = lines[len(lines)-10:]
	}
	return "\nLog " + path + ":\n" + strings.Join(lines, "\n")
}
