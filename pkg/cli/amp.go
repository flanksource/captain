package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/session/amp"
)

type AmpThreadsOptions struct {
	Limit int `flag:"limit" help:"Most recently updated threads to list (default 20)"`
}

type AmpNewOptions struct {
	Project string   `flag:"project" help:"Amp project to start the thread in: its ID or namespace/name"`
	Text    string   `flag:"text" help:"First message of the thread"`
	Title   string   `flag:"title" help:"Thread title; Amp generates one when empty"`
	Mode    string   `flag:"mode" help:"Amp agent mode, such as medium; the project default when empty"`
	Labels  []string `flag:"label" help:"Labels to attach to the thread"`
}

func ampClient() (*amp.Client, error) {
	token, err := amp.ResolveToken()
	if err != nil {
		return nil, err
	}
	return amp.New(token.Token), nil
}

// RunAmpThreads lists the account's Amp threads, most recently updated first.
func RunAmpThreads(ctx context.Context, opts AmpThreadsOptions) ([]amp.Thread, error) {
	client, err := ampClient()
	if err != nil {
		return nil, err
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 20
	}
	return client.ListThreads(ctx, time.Time{}, limit)
}

// RunAmpNew starts an Amp orb thread. Captain's monitor mirrors it into a
// session on its next Amp sync.
func RunAmpNew(ctx context.Context, opts AmpNewOptions) (amp.CreatedThread, error) {
	if strings.TrimSpace(opts.Project) == "" || strings.TrimSpace(opts.Text) == "" {
		return amp.CreatedThread{}, fmt.Errorf("--project and --text are required")
	}
	client, err := ampClient()
	if err != nil {
		return amp.CreatedThread{}, err
	}
	return client.Create(ctx, amp.CreateThreadRequest{
		Project: strings.TrimSpace(opts.Project), Message: opts.Text,
		Title: strings.TrimSpace(opts.Title), AgentMode: strings.TrimSpace(opts.Mode), Labels: opts.Labels,
	})
}
