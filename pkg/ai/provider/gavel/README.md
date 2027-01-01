# Gavel agent provider

Use `github.com/flanksource/captain/pkg/ai/provider/gavel` to run a Claude agent in the signed-in person's Gavel workspace. Install the provider with `go get github.com/flanksource/captain/pkg/ai/provider/gavel` after the Captain and Gavel SDK releases are available.

The host owns sign-in, encrypted storage, organization policy and MCP consent. Register a public OAuth client with `mcpauth.Config.DiscoverResource` and `RegisterPublic` for the Gavel origin plus `agents.Path`, or use a previously registered client ID. Request the link with `agents.Client.RequestLink` and send the user to its approval URL. Check the link and personal key before advertising availability.

```go
func run(ctx context.Context, connect func(context.Context) (gavel.Connection, error)) (*api.Response, error) {
    p, err := gavel.New(gavel.Config{
        Model: api.Model{Name: "claude-sonnet-5-5", Mode: api.ModeAgent},
        Connect: connect,
    })
    if err != nil {
        return nil, err
    }
    return p.Execute(ctx, api.Spec{Prompt: api.Prompt{User: "Summarize the workspace."}})
}
```

- `Model` selects one Claude agent. Fallbacks, temperature, reasoning effort and attachments are unsupported.
- `Connect` runs for each turn. Resolve the caller from context, recheck consent and return the authenticated SDK client and a fresh MCP token for token-based links.
- `System` supplies optional application instructions before the turn's system prompt.
- `OnRefusal` translates typed Gavel errors into application guidance, for example when a link has been removed.

For chat, use `ExecuteStream` and persist the returned session ID for the next turn. Cancel the context to stop a run. Pass the caller's availability to `Models`, apply the host's allowlist and supply those rows to `Runtimes`. Use `aichat.Admission` to apply application limits before profile creation and check the resolved model again in the provider resolver.

Run the self-contained example and contract checks with `gavel test ./pkg/ai/provider/gavel`. The tests use a local HTTP server and require no subscription.
