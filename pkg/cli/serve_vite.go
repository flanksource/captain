package cli

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/flanksource/captain/pkg/cli/webapp"
	"github.com/flanksource/deps"
)

func startCaptainUI(ctx context.Context, opts ServeOptions, apiPort int, output io.Writer) (http.Handler, error) {
	serve := deps.ServeOptions{Context: ctx, Dev: opts.Dev, Output: output}
	if !opts.Dev {
		assets, err := fs.Sub(webapp.FS, "dist/app")
		if err != nil {
			return nil, err
		}
		serve.Embedded = assets
		return newCaptainUIHandler(serve)
	}
	var err error
	serve.Directory, err = captainWebappDevDir()
	if err != nil {
		return nil, err
	}
	host := opts.Host
	switch host {
	case "0.0.0.0":
		host = "127.0.0.1"
	case "::":
		host = "::1"
	}
	serve.DevEnv = []string{"CAPTAIN_API_URL=http://" + net.JoinHostPort(host, strconv.Itoa(apiPort))}
	if opts.UIPort != 0 {
		// Deps allocates its own port when it starts Vite. An explicit port uses its existing-server mode.
		serve.ViteURL, err = startCaptainViteOnPort(serve, opts.UIPort)
		if err != nil {
			return nil, err
		}
	}
	return newCaptainUIHandler(serve)
}

func newCaptainUIHandler(opts deps.ServeOptions) (http.Handler, error) {
	handler, err := deps.Serve(deps.AssetPackage{}, opts)
	if err != nil && !opts.Dev {
		return nil, fmt.Errorf("serve embedded Captain UI (build with make build): %w", err)
	}
	return handler, err
}

func startCaptainViteOnPort(opts deps.ServeOptions, port int) (string, error) {
	cmd := exec.CommandContext(opts.Context, "pnpm", "exec", "vite", "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--strictPort")
	cmd.Dir = opts.Directory
	cmd.Env = append(os.Environ(), opts.DevEnv...)
	cmd.Stdout, cmd.Stderr = opts.Output, opts.Output
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("start Vite dev server in %s: %w", opts.Directory, err)
	}
	go func() {
		if err := cmd.Wait(); err != nil && opts.Context.Err() == nil {
			log.Errorf("Vite dev server stopped: %v", err)
		}
	}()
	return "http://" + net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}

func captainWebappDevDir() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("locate webapp source: %w", err)
	}
	root := repoRoot(cwd)
	if root == "" {
		return "", fmt.Errorf("locate webapp source: %s is not inside the captain repository", cwd)
	}
	dir := filepath.Join(root, "pkg", "cli", "webapp")
	if _, err := os.Stat(filepath.Join(dir, "package.json")); err != nil {
		return "", fmt.Errorf("webapp/package.json not found at %s: %w", dir, err)
	}
	return dir, nil
}
