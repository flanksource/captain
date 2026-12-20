package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/credsync"
)

func (opts SubstrateConfigureOptions) setupCodex(ctx context.Context, options map[string]any) error {
	if opts.CodexAuthSecret == "" || opts.CodexAuthSecret == "none" {
		return nil
	}
	cluster, _ := options["codexAuthContext"].(string)
	ns, name, ok := strings.Cut(opts.CodexAuthSecret, "/")
	if !ok || cluster == "" {
		return errors.New("configure a Kubernetes context and namespace/secret for Codex")
	}
	client, _, err := kubernetesClient(kubeClientOptions{Context: cluster, Kubeconfig: opts.Kubeconfig, Namespace: ns})
	if err != nil {
		return err
	}
	auth := credsync.CodexAuth{Name: name, Secrets: client.CoreV1().Secrets(ns)}
	if !opts.CodexLogin {
		return auth.EnableWriteBack(ctx)
	}
	return loginCodex(ctx, auth)
}

func loginCodex(ctx context.Context, auth credsync.CodexAuth) (err error) {
	home, err := os.MkdirTemp("", "captain-codex-login-*")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(home)) }()
	if err := os.WriteFile(filepath.Join(home, "config.toml"), []byte("cli_auth_credentials_store = \"file\"\n"), 0600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "codex", "login", "--device-auth")
	cmd.Dir = home
	cmd.Env = append(os.Environ(), "CODEX_HOME="+home)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stderr, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("run Codex device login: %w", err)
	}
	data, err := os.ReadFile(filepath.Join(home, credsync.CodexAuthFile))
	if err != nil {
		return fmt.Errorf("read new Codex login: %w", err)
	}
	return auth.CreateLogin(ctx, data)
}
