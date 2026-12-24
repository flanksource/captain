// Copy and links for the landing page. Sources: gtm/products/captain/README.md and
// messaging.md (positioning, approved lines), the repo README (commands), and
// .goreleaser.yaml (release archive names).

export const LINKS = {
  quickStart: "/quickstart/",
  docs: "/overview/",
  prompts: "/prompts/",
  promptFormat: "/prompts/format/",
  promptCli: "/prompts/cli/",
  verification: "/agents/verification/",
  sessions: "/sessions/",
  serve: "/serve/",
  embedding: "/agents/embedding/",
  sandboxes: "/sandboxes/",
  configuration: "/configuration/",
  github: "https://github.com/flanksource/captain",
  releases: "https://github.com/flanksource/captain/releases/latest",
  flanksource: "https://flanksource.com",
} as const;

export type InstallTarget = { id: string; label: string; archive: string };

// goreleaser builds linux and darwin for amd64 and arm64 as captain_<os>_<arch>.tar.gz,
// each holding the captain binary and README.md.
export const INSTALL_TARGETS: InstallTarget[] = [
  { id: "darwin-arm64", label: "macOS arm64", archive: "captain_darwin_arm64.tar.gz" },
  { id: "darwin-amd64", label: "macOS x86-64", archive: "captain_darwin_amd64.tar.gz" },
  { id: "linux-amd64", label: "Linux x86-64", archive: "captain_linux_amd64.tar.gz" },
  { id: "linux-arm64", label: "Linux arm64", archive: "captain_linux_arm64.tar.gz" },
];

export function installCommand(target: InstallTarget) {
  return `curl -fsSL https://github.com/flanksource/captain/releases/latest/download/${target.archive} | tar -xz captain`;
}

export type TerminalLine = { kind: "command" | "continuation" | "comment"; text: string };

export const PROMPT_FILE = [
  "---",
  "name: Review a package",
  "model: agent:sonnet",
  "permissions:",
  "  access: read-only",
  "budget:",
  "  timeout: 10m",
  "---",
  "Review {{target}} for correctness.",
];

export const TERMINAL: TerminalLine[] = [
  { kind: "command", text: "captain prompt render review.prompt --json" },
  { kind: "comment", text: "# preview the request; no model call" },
  { kind: "command", text: "captain prompt run review.prompt \\" },
  { kind: "continuation", text: "    -M agent:sonnet -M agent:gpt-6.2-sol" },
  { kind: "comment", text: "# one run per runtime, in parallel" },
  { kind: "command", text: "captain verify --command 'make build'" },
  { kind: "command", text: "captain cost --group-by model" },
];

export const FIRST_RUN = "captain prompt run --model agent:sonnet -p 'Explain this repository'";
