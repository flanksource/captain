package process

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	vendoredClaudeCommand = "/Users/acme/Library/Caches/captain/claude-agent/node_modules/sdk/claude --model opus"
	captainServeCommand   = "/private/var/folders/build/captain serve --dev"
	claudeInCaptain       = "/opt/homebrew/bin/claude --cwd /Users/acme/src/captain"
)

var _ = Describe("agent process semantics", func() {
	DescribeTable("classifies the executable without treating arguments as ownership",
		func(command, expected string) {
			Expect(Source(command)).To(Equal(expected))
		},
		Entry("vendored Claude", vendoredClaudeCommand, "claude"),
		Entry("Claude working in Captain", claudeInCaptain, "claude"),
		Entry("Claude waiter", "/bin/captain-hook claude wait", ""),
		Entry("Codex notification", "captain-hook codex notify", ""),
		Entry("shell running the scan", "zsh -c captain sessions ps --source claude", ""),
		Entry("non-agent subcommand", "some-tool codex --resume work", ""),
		Entry("Codex launcher", "node /usr/local/lib/node_modules/@openai/codex/bin/codex.js", "codex"),
		Entry("Claude launcher", "node /lib/node_modules/@anthropic-ai/claude-code/cli.js --resume task", "claude"),
		Entry("unrelated script", "node /tmp/script.js claude", ""),
		Entry("Codex daemon", "codex app-server --listen stdio://", ""),
		Entry("Captain itself", captainServeCommand, ""),
		Entry("cmux Claude hook spool forwarder", "/Applications/cmux.app/Contents/Resources/bin/cmux hooks claude spool-forwarder", ""),
		Entry("cmux Claude hook inbox wait", "/Applications/cmux.app/Contents/Resources/bin/cmux hooks claude inbox-wait", ""),
		Entry("Claude desktop", "/Applications/Claude.app/Contents/MacOS/Claude", ""),
		Entry("Codex desktop helper", "/Applications/Codex.app/Contents/Frameworks/Codex Framework.framework/Helpers/browser_crashpad_handler", ""),
		Entry("Codex", "/Users/acme/.local/bin/codex-darwin-arm64 exec", "codex"),
		Entry("Codex MCP", "/Users/acme/.local/bin/codex mcp-server", ""),
		Entry("unrelated", "/usr/bin/vim notes.md", ""),
	)

	DescribeTable("extracts an explicit Claude session identity",
		func(command, expected string) {
			Expect(SessionIDFromCommand(command)).To(Equal(expected))
		},
		Entry("session id", "claude --session-id session-a", "session-a"),
		Entry("resume", "claude --resume=session-b", "session-b"),
		Entry("none", "codex app-server", ""),
	)

	It("reads agent identity from the captured environment", func() {
		source, sessionID := IdentityFromEnvironment(map[string]string{"CLAUDE_CODE_SESSION_ID": "session-a"})
		Expect(source).To(Equal("claude"))
		Expect(sessionID).To(Equal("session-a"))
	})
})
