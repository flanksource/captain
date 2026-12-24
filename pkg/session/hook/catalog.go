package hook

import (
	"path/filepath"
	"strings"
)

// Binary is the hook receiver captain installs into agents.
const Binary = "captain-hook"

// LegacyClaudeCommand marks the hook entries `captain hook monitor install`
// wrote before captain-hook existed; installs replace them.
const LegacyClaudeCommand = "hook monitor notify --provider claude"

// ClaudeHook is one Claude Code hook captain installs.
type ClaudeHook struct {
	Event string
	// Args follow the captain-hook binary on the command line.
	Args        []string
	Timeout     int
	Async       bool
	AsyncRewake bool
}

// notifyTimeout bounds a notify hook; it records state and posts within 1s.
const notifyTimeout = 10

// ClaudeHooks is the catalog every install path reads: the user-level
// settings.json install, the per-launch --settings document and the
// claude-agent SDK's in-process hooks. Start and end bind and tear down the
// session; the middle events signal progress worth recording and ingesting.
//
// The wait hooks arm captain's waiter whenever the agent goes idle, so a
// message queued in its inbox wakes it.
var ClaudeHooks = []ClaudeHook{
	{Event: "SessionStart", Args: []string{"claude", "notify"}, Timeout: notifyTimeout},
	{Event: "SessionStart", Args: waitArgs, Timeout: WaitTimeout, Async: true, AsyncRewake: true},
	{Event: "UserPromptSubmit", Args: []string{"claude", "notify"}, Timeout: notifyTimeout},
	{Event: "Stop", Args: []string{"claude", "notify"}, Timeout: notifyTimeout},
	{Event: "Stop", Args: waitArgs, Timeout: WaitTimeout, Async: true, AsyncRewake: true},
	{Event: "StopFailure", Args: waitArgs, Timeout: WaitTimeout, Async: true, AsyncRewake: true},
	{Event: "SubagentStop", Args: []string{"claude", "notify"}, Timeout: notifyTimeout},
	{Event: "SessionEnd", Args: []string{"claude", "notify"}, Timeout: notifyTimeout},
}

var waitArgs = []string{"claude", "wait"}

// ClaudeNotifyEvents lists, in order, the events whose notify hook reports to
// captain serve; in-process SDK hooks subscribe to the same set.
func ClaudeNotifyEvents() []string {
	var events []string
	seen := map[string]bool{}
	for _, h := range ClaudeHooks {
		if h.Args[1] == "notify" && !seen[h.Event] {
			seen[h.Event] = true
			events = append(events, h.Event)
		}
	}
	return events
}

// Command renders the shell command Claude Code runs for h. url, when set,
// pins the captain serve instance the hook reports to.
func (h ClaudeHook) Command(binary, url string) string {
	parts := []string{shellQuote(binary)}
	for _, arg := range h.Args {
		parts = append(parts, shellQuote(arg))
	}
	if url != "" {
		parts = append(parts, "--url", shellQuote(url))
	}
	return strings.Join(parts, " ")
}

// ClaudeCommandHook is one command entry in a Claude settings hooks block.
type ClaudeCommandHook struct {
	Type        string `json:"type"`
	Command     string `json:"command"`
	Timeout     int    `json:"timeout,omitempty"`
	Async       bool   `json:"async,omitempty"`
	AsyncRewake bool   `json:"asyncRewake,omitempty"`
}

type ClaudeMatcher struct {
	Matcher string              `json:"matcher,omitempty"`
	Hooks   []ClaudeCommandHook `json:"hooks"`
}

// ClaudeSettings is the hooks block of a Claude settings document running the
// whole catalog through binary.
func ClaudeSettings(binary, url string) map[string][]ClaudeMatcher {
	settings := map[string][]ClaudeMatcher{}
	for _, h := range ClaudeHooks {
		settings[h.Event] = append(settings[h.Event], ClaudeMatcher{Hooks: []ClaudeCommandHook{h.Entry(binary, url)}})
	}
	return settings
}

// Entry is h as a Claude settings command entry.
func (h ClaudeHook) Entry(binary, url string) ClaudeCommandHook {
	return ClaudeCommandHook{
		Type: "command", Command: h.Command(binary, url), Timeout: h.Timeout,
		Async: h.Async, AsyncRewake: h.AsyncRewake,
	}
}

// Capability is what captain's hooks give it for one way an agent runs: how it
// learns the live session's state, pulls queued messages into a prompt, wakes
// an idle agent, pushes a message in, and learns the agent read it.
type Capability struct {
	Agent   string `json:"agent"`
	Record  string `json:"record"`
	Pull    string `json:"pull"`
	Wake    string `json:"wake"`
	Push    string `json:"push"`
	Receipt string `json:"receipt"`
}

const unsupported = "-"

// Capabilities is the declared matrix `captain hook matrix` prints; delivery
// follows it (pkg/session/deliver).
var Capabilities = []Capability{
	{Agent: "claude (captain-hook)", Record: "state file on every hook", Pull: "UserPromptSubmit/SessionStart additionalContext",
		Wake: "Stop/StopFailure/SessionStart asyncRewake waiter", Push: "CLAUDE_CODE_MESSAGING_SOCKET", Receipt: "hook hand-off; transcript frame"},
	{Agent: "codex (captain-hook notify)", Record: "state file on agent-turn-complete", Pull: unsupported,
		Wake: unsupported, Push: "codex queue --thread", Receipt: "transcript frame"},
	{Agent: "claude-agent SDK", Record: "in-process hooks post to serve", Pull: unsupported,
		Wake: unsupported, Push: "chat steer (captain-launched)", Receipt: unsupported},
	{Agent: "any agent in a cmux pane", Record: unsupported, Pull: unsupported,
		Wake: "cmux inbox-wait (24h)", Push: "cmux agent message", Receipt: "transcript frame when hooked"},
}

// StatusLineArgs follow the captain-hook binary in a Claude statusLine command.
var StatusLineArgs = []string{"claude", "statusline"}

// StatusLineMarkers identify a statusLine command captain owns: captain-hook's,
// and the `captain hook monitor statusline` one earlier installs wrote.
var StatusLineMarkers = []string{Binary + " claude statusline", "hook monitor statusline"}

// StatusLineCommand is the Claude statusLine command running captain-hook.
func StatusLineCommand(binary, url string) string {
	return ClaudeHook{Args: StatusLineArgs}.Command(binary, url)
}

// CodexNotify is the argv codex runs as its notify program.
func CodexNotify(binary, url string) []string {
	argv := []string{binary, "codex", "notify"}
	if url != "" {
		argv = append(argv, "--url", url)
	}
	return argv
}

// CommandLine is an installed captain-hook command read back from an agent's
// configuration.
type CommandLine struct {
	Binary string
	Args   []string
	URL    string
}

// ParseCommand reverses Command: it splits a command rendered by shellQuote
// and reports false for anything that is not a captain-hook invocation.
func ParseCommand(command string) (CommandLine, bool) {
	words, ok := shellWords(command)
	if !ok {
		return CommandLine{}, false
	}
	return ParseArgv(words)
}

// ParseArgv reads a captain-hook argv, such as codex's notify program.
func ParseArgv(words []string) (CommandLine, bool) {
	if len(words) < 2 || filepath.Base(words[0]) != Binary {
		return CommandLine{}, false
	}
	line := CommandLine{Binary: words[0]}
	for i := 1; i < len(words); i++ {
		if words[i] == "--url" && i+1 < len(words) {
			line.URL = words[i+1]
			i++
			continue
		}
		line.Args = append(line.Args, words[i])
	}
	return line, true
}

// shellWords splits the bare and single-quoted words shellQuote produces.
func shellWords(s string) ([]string, bool) {
	var words []string
	var word strings.Builder
	inWord, quoted, escaped := false, false, false
	for _, r := range s {
		switch {
		case escaped:
			word.WriteRune(r)
			escaped = false
		case quoted && r == '\'':
			quoted = false
		case quoted:
			word.WriteRune(r)
		case r == '\'':
			quoted, inWord = true, true
		case r == ' ':
			if inWord {
				words = append(words, word.String())
				word.Reset()
				inWord = false
			}
		case r == '\\':
			escaped, inWord = true, true
		default:
			word.WriteRune(r)
			inWord = true
		}
	}
	if quoted {
		return nil, false
	}
	if inWord {
		words = append(words, word.String())
	}
	return words, true
}

// shellQuote leaves plain words bare and single-quotes the rest for /bin/sh.
func shellQuote(s string) string {
	plain := func(r rune) bool {
		return strings.ContainsRune("/-_.:=", r) || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
	}
	if s != "" && strings.IndexFunc(s, func(r rune) bool { return !plain(r) }) < 0 {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
