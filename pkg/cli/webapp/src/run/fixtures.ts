import type {
  AIPromptRunValue,
  RuntimeCatalogFamily,
  SessionPendingTool,
  UnifiedSessionInput,
} from "@flanksource/clicky-ui/ai";
import type { ChatModel } from "@flanksource/clicky-ui/chat";
import type { GitDiffPayload, GitFileChangeItem } from "@flanksource/clicky-ui/data";
import type { PromptDetail } from "../promptData";
import type { RunMember, RunMonitorProps } from "./RunMonitor";
import type { RunGitView, RunPlace, RunWorkspace } from "./types";

// Design data for `/run?fixture=<name>`, served by the dev server only.

const DIRECTORY = "/Users/you/src/captain";

export const PLACE: RunPlace = { directory: DIRECTORY, branch: "fix/session-deliver", dirty: 3 };
export const PLACE_WITHOUT_GIT: RunPlace = { directory: "/Users/you/notes", dirty: 0, gitUnavailable: "Not a git repository" };
export const BRANCHES = ["main", "fix/session-deliver", "origin/main"];

export const PROMPT: PromptDetail = {
  id: "review",
  name: "review",
  description: "Reviews a package for correctness bugs and fixes them",
  sourceKind: "local",
  sourceId: "local",
  source: ".captain/prompts",
  path: `${DIRECTORY}/.captain/prompts/review.prompt`,
  relPath: ".captain/prompts/review.prompt",
  writable: true,
  content: "Review {{target}}",
  inputSchema: {
    type: "object",
    required: ["target"],
    properties: {
      target: { type: "string", title: "Target", description: "Package or directory to review" },
      severity: { type: "string", title: "Severity", enum: ["low", "medium", "high"], default: "medium" },
    },
  },
  run: {},
};

export const PROMPTS = [PROMPT, { ...PROMPT, id: "commit", name: "commit", description: "Writes a commit message", relPath: ".captain/prompts/commit.prompt" }];

export const RUN_VALUE: AIPromptRunValue = {
  variables: { target: "pkg/cli", severity: "high" },
  spec: { model: "claude-opus-5-6", mode: "agent", effort: "high" },
  chat: true,
};

export const MODELS: ChatModel[] = [
  model("claude-opus-5-6", "anthropic", "Claude Opus 5.6"),
  model("claude-sonnet-5-6", "anthropic", "Claude Sonnet 5.6"),
];

export const RUNTIMES: RuntimeCatalogFamily[] = [
  {
    family: "claude",
    provider: "anthropic",
    catalogPrefix: "anthropic",
    modes: (["agent", "cli", "api"] as const).map((mode) => ({ mode, defaultModel: "claude-opus-5-6", schema: {} as never })),
  },
];

function model(id: string, provider: string, label: string): ChatModel {
  return { id, provider, label, reasoning: true, configured: true, supportedEfforts: ["low", "medium", "high"], contextWindow: 200_000 };
}

const WORKTREE: RunWorkspace = {
  directory: DIRECTORY,
  branch: "captain/7f3a9c21",
  base: { sha: "87a2c293f0c1", branch: "main" },
  worktree: { path: "/Users/you/src/.shell/worktrees/captain-7f3a9c21", kept: true },
};
const CHECKOUT: RunWorkspace = { directory: DIRECTORY, branch: "fix/session-deliver", base: { sha: "87a2c293f0c1" } };

const CHANGED: GitFileChangeItem[] = [
  { path: "pkg/cli/session_deliver.go", status: "modified", additions: 12, deletions: 3 },
  { path: "pkg/cli/session_deliver_retry.go", status: "added", additions: 58, deletions: 0 },
  { path: "pkg/cli/session_deliver_retry_test.go", status: "added", additions: 41, deletions: 0 },
  { path: "pkg/cli/session_send_legacy.go", status: "deleted", additions: 0, deletions: 14 },
];

const GIT: RunGitView = {
  state: "ready",
  changed: CHANGED,
  commits: [{ sha: "a91c0de44b17", shortSha: "a91c0de", title: "fix(session): return delivery errors", committedAt: "2026-12-22T09:41:00Z", additions: 12, deletions: 3, changedFiles: 1 }],
  earlier: [],
};
const CHECKOUT_GIT: RunGitView = {
  ...GIT,
  commits: [],
  earlier: [
    { path: "README.md", status: "modified", additions: 4, deletions: 1 },
    { path: "pkg/cli/session_deliver.go", status: "modified", additions: 2, deletions: 2 },
    { path: "scratch.md", status: "added", additions: 9, deletions: 0 },
  ],
};

const DIFF = `diff --git a/pkg/cli/session_deliver.go b/pkg/cli/session_deliver.go
--- a/pkg/cli/session_deliver.go
+++ b/pkg/cli/session_deliver.go
@@ -39,8 +39,8 @@ func deliver(ctx context.Context, id string) error {
 	target, err := resolve(ctx, id)
 	if err != nil {
-		return nil
+		return fmt.Errorf("deliver to %s: %w", id, err)
 	}
-	return target.Send(ctx)
+	return retry(ctx, target.Send)
 }
`;

export async function loadFixtureDiff(): Promise<GitDiffPayload> {
  return { diff: DIFF };
}

const SESSION: UnifiedSessionInput = {
  id: "0b1f6c7e-2d55-4f0e-9a51-1f6b7f3a9c21",
  source: "claude",
  model: "claude-opus-5-6",
  cwd: DIRECTORY,
  usage: { inputTokens: 41_200, outputTokens: 2_310, totalTokens: 43_510 },
  context: { usedTokens: 43_510, windowTokens: 200_000, freePercent: 78 },
  messages: [
    { id: "m1", role: "user", parts: [{ type: "text", text: "Review pkg/cli for correctness bugs of high severity and fix them." }] },
    { id: "m2", role: "assistant", parts: [{ type: "text", text: "I'll start with the session handlers, where delivery errors can be lost." }] },
    { id: "m3", role: "assistant", parts: [tool("t1", "Read", { file_path: `${DIRECTORY}/pkg/cli/session_deliver.go` }, "package cli\n…")] },
    {
      id: "m4",
      role: "assistant",
      parts: [tool("t2", "Edit", { file_path: `${DIRECTORY}/pkg/cli/session_deliver.go`, old_string: "return nil", new_string: 'return fmt.Errorf("deliver to %s: %w", id, err)' }, "Edited")],
    },
    { id: "m5", role: "assistant", parts: [{ type: "text", text: "`deliver` returned `nil` when the target could not be resolved, so callers reported success. It now returns the error, and transient sends are retried." }] },
  ],
};

function tool(id: string, name: string, input: unknown, output?: string) {
  return { type: "dynamic-tool", toolName: name, toolCallId: id, state: output ? "output-available" : "input-available", input, ...(output ? { output } : {}) };
}

const PENDING: SessionPendingTool = { tool: "Bash", toolCallId: "t3", input: { command: "make test" } };

const CAPABILITIES = { interrupt: true, steer: true, followUp: true, resume: true, setPermissionMode: true };
const RUN = { title: "review", costUSD: 0.18, elapsed: "1m 12s" };
const RESUME = "captain prompt run --resume 0b1f6c7e-2d55-4f0e-9a51-1f6b7f3a9c21 -p '…'";
const noop = () => {};

function monitor(overrides: Partial<RunMonitorProps> & { phase: RunMonitorProps["run"]["phase"] }): RunMonitorProps {
  const { phase, ...rest } = overrides;
  return {
    run: { ...RUN, phase },
    workspace: WORKTREE,
    git: GIT,
    session: SESSION,
    exitMode: "result",
    resumeCommand: RESUME,
    chat: {
      status: phase === "idle" ? "idle" : "running",
      capabilities: CAPABILITIES,
      onSubmit: noop,
      onInterrupt: noop,
      permissionMode: "acceptEdits",
      permissionModes: ["default", "acceptEdits", "plan"],
      permissionFamily: "claude",
      onPermissionModeChange: noop,
    },
    loadDiff: loadFixtureDiff,
    loadCommitDiff: loadFixtureDiff,
    onStop: noop,
    onFinish: noop,
    onNewRun: noop,
    ...rest,
  };
}

const MEMBERS: RunMember[] = [
  { id: "opus", label: "Claude Opus 5.6", phase: "running" },
  { id: "sonnet", label: "Claude Sonnet 5.6", phase: "finished" },
];

/** Each monitor state of the design, by fixture name. */
export const MONITOR_FIXTURES: Record<string, RunMonitorProps> = {
  starting: monitor({ phase: "starting", session: { messages: [] }, git: { state: "loading" } }),
  running: monitor({ phase: "running" }),
  approval: monitor({ phase: "running", pendingTools: [PENDING], onDecision: noop }),
  checkout: monitor({ phase: "running", workspace: CHECKOUT, git: CHECKOUT_GIT }),
  idle: monitor({ phase: "idle" }),
  finished: monitor({ phase: "finished" }),
  detached: monitor({ phase: "finished", exitMode: "detached" }),
  failed: monitor({ phase: "failed", error: "claude agent: usage limit reached; resets at 14:00" }),
  disconnected: monitor({ phase: "disconnected" }),
  "not-found": {
    ...monitor({ phase: "missing", session: { messages: [] }, git: { state: "loading" } }),
    run: { title: "review", phase: "missing" },
    workspace: { directory: DIRECTORY },
  },
  sandbox: monitor({ phase: "running", workspace: { directory: DIRECTORY }, git: { state: "sandbox", name: "builder-1" } }),
  "no-git": monitor({ phase: "running", workspace: { directory: PLACE_WITHOUT_GIT.directory }, git: { state: "unavailable", reason: "Not a git repository" } }),
  compare: monitor({ phase: "running", workspace: CHECKOUT, git: { ...CHECKOUT_GIT, combined: true } as RunGitView, members: MEMBERS, activeMember: "opus", onSelectMember: noop }),
};
