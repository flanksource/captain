package substraterun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/credsync"
	"github.com/flanksource/captain/pkg/substrate"
	"k8s.io/apimachinery/pkg/util/validation"
	core "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/tools/clientcmd"
)

const (
	codexRoot = "/tmp/captain-codex"
	codexHome = codexRoot + "/.codex"
	authPath  = codexHome + "/" + credsync.CodexAuthFile
)

type codexSecret struct {
	context, namespace, name string
}

func (o *options) configureCodex(in backendOptions) error {
	if in.CodexAuthSecret == "" && in.CodexAuthContext == "" {
		return nil
	}
	ns, name, _ := strings.Cut(in.CodexAuthSecret, "/")
	if len(validation.IsDNS1123Label(ns)) != 0 || len(validation.IsDNS1123Subdomain(name)) != 0 || strings.TrimSpace(in.CodexAuthContext) == "" {
		return errors.New("codexAuthSecret requires namespace/name and codexAuthContext (use --kube-context)")
	}
	if in.KeepEnvironment {
		return errors.New("codexAuthSecret cannot be used with keepEnvironment")
	}
	for _, key := range []string{"OPENAI_API_KEY", "CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "CODEX_HOME", "OPENAI_BASE_URL"} {
		if _, ok := in.Env[key]; ok {
			return fmt.Errorf("codexAuthSecret conflicts with env.%s", key)
		}
	}
	for _, c := range o.egress.Credentials {
		if c.Host == "api.openai.com" || c.Host == "chatgpt.com" || c.Host == "auth.openai.com" || c.Env == "OPENAI_API_KEY" {
			return errors.New("codexAuthSecret conflicts with OpenAI gateway credentials")
		}
	}
	for _, host := range []string{"chatgpt.com", "auth.openai.com"} {
		hp := substrate.HostPort{Host: host, Port: 443}
		if !slices.Contains(o.egress.Passthrough, hp) {
			o.egress.Passthrough = append(o.egress.Passthrough, hp)
		}
	}
	o.codex = &codexSecret{context: in.CodexAuthContext, namespace: ns, name: name}
	return nil
}

func (s codexSecret) auth() (credsync.CodexAuth, error) {
	rules := clientcmd.NewDefaultClientConfigLoadingRules()
	cfg, err := rules.Load()
	if err != nil {
		return credsync.CodexAuth{}, err
	}
	config, err := clientcmd.NewNonInteractiveClientConfig(*cfg, s.context, &clientcmd.ConfigOverrides{}, rules).ClientConfig()
	if err != nil {
		return credsync.CodexAuth{}, fmt.Errorf("load Codex Secret context %q: %w", s.context, err)
	}
	client, err := core.NewForConfig(config)
	if err != nil {
		return credsync.CodexAuth{}, err
	}
	return credsync.CodexAuth{Secrets: client.Secrets(s.namespace), Name: s.name}, nil
}

func installCodexAuth(ctx context.Context, env *substrate.Env, auth credsync.CodexAuth) (func() error, error) {
	session, err := auth.Acquire(ctx, env.ID())
	if err != nil {
		return nil, err
	}
	finish := func(data []byte) error {
		save, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		return session.Finish(save, data)
	}
	if err := env.WriteFile(ctx, authPath, 0600, bytes.NewReader(session.File)); err != nil {
		return nil, errors.Join(err, finish(nil))
	}
	return func() error {
		read, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		data, err := readCodexAuth(read, env)
		return errors.Join(err, finish(data))
	}, nil
}

func readCodexAuth(ctx context.Context, env *substrate.Env) ([]byte, error) {
	file, err := env.ReadFile(ctx, authPath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, errors.New("auth.json exceeds the Kubernetes Secret size limit")
	}
	return data, nil
}
