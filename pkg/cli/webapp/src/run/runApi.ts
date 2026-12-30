import type { AIPromptRunValue, RuntimeCatalogFamily, SessionPendingTool, SessionToolDecision, SessionUIMessage } from "@flanksource/clicky-ui/ai";
import type { GitCommitItem, GitDiffPayload, GitFileChangeItem } from "@flanksource/clicky-ui/data";
import type { PromptRunStreamState, RunApprovalFrame, RunWorkspaceFrame } from "../hooks/usePromptRunStream";
import type { PromptDetail } from "../promptData";
import { initialPromptDetailState, isScratchPrompt } from "../promptDetailState";
import { approvalDecisionBody } from "../sessionApprovals";
import type { RunExitMode, RunPhase, RunPlace, RunWorkspace } from "./types";
import { withNewWorktree, worktreeChoice } from "./worktree";

const RUNS = "/api/captain/prompt/runs";

/** What `captain prompt run --ui` was started with. */
export type RunSeed = {
  place: RunPlace;
  branches: string[];
  exitMode: RunExitMode;
  prompt?: string;
} & Pick<AIPromptRunValue, "variables" | "presets" | "spec" | "runtimes">;

export type RunGitResponse = {
  changed: GitFileChangeItem[];
  commits: GitCommitItem[];
  earlier: GitFileChangeItem[];
  combined?: boolean;
};

export const fetchRunSeed = () => getJSON<RunSeed>("/api/captain/prompt/ui");

export const fetchRunGit = (runId: string) => getJSON<RunGitResponse>(`${RUNS}/${encodeURIComponent(runId)}/git`);

export const fetchRunDiff = (runId: string, query: { path: string } | { commit: string }) =>
  getJSON<GitDiffPayload>(`${RUNS}/${encodeURIComponent(runId)}/git/diff?${new URLSearchParams(query)}`);

export async function finishRun(runId: string) {
  const response = await request(`${RUNS}/${encodeURIComponent(runId)}/finish`, { method: "POST" });
  if (!response.ok) throw new Error((await response.text()).trim() || `Finish failed with ${response.status}`);
}

// A typed request opens only if its row is new, and a tool call's row streams in
// before its approval: these kinds use the plain row, which always shows its buttons.
const PLAIN_KINDS = new Set(["command", "filesystem", "network"]);

export const pendingTools = (approvals: RunApprovalFrame[] = []): SessionPendingTool[] =>
  approvals.map(({ id, request }) => ({
    approvalId: id,
    tool: request.tool,
    ...(PLAIN_KINDS.has(request.kind) ? {} : { kind: request.kind, request }),
    ...(request.input ? { input: request.input } : {}),
    ...(request.toolUseId ? { toolCallId: request.toolUseId } : {}),
  }));

/**
 * The run's transcript. The live stream replays everything the run did, and the
 * saved session files the same messages under ids of its own, so the saved one
 * supplies only what precedes the stream. The stream has no initial prompt, and
 * the saved session may not yet, so the run's own frame provides it.
 */
export function runTranscript(
  saved: SessionUIMessage[] = [],
  live: SessionUIMessage[],
  prompt?: string,
): SessionUIMessage[] {
  const first = live[0];
  if (!first && saved.length > 0) return saved;
  const start = first ? saved.findIndex((message) => sameMessage(message, first)) : -1;
  const before = start < 0 ? saved : saved.slice(0, start);
  const lastReply = before.map((message) => message.role).lastIndexOf("assistant");
  const prompted = before
    .slice(lastReply + 1)
    .some((message) => message.role === "user" && message.parts.some((part) => part.text?.trim()));
  const opening = prompt?.trim() && !prompted ? [{ id: "run-prompt", role: "user", parts: [{ type: "text", text: prompt }] }] : [];
  return [...before.map(withoutTimestamp), ...opening, ...live];
}

/** The inspector sorts by timestamp, and streamed messages have none: a dated one would sort after them all. */
function withoutTimestamp(message: SessionUIMessage): SessionUIMessage {
  if (!message.provenance?.timestamp) return message;
  const { timestamp: _timestamp, ...provenance } = message.provenance;
  return { ...message, provenance };
}

function sameMessage(saved: SessionUIMessage, live: SessionUIMessage) {
  if (saved.id && saved.id === live.id) return true;
  if (saved.role !== live.role) return false;
  return live.parts.some(
    (part) =>
      saved.parts.some(
        (other) =>
          (part.toolCallId && other.toolCallId === part.toolCallId) ||
          // A streaming message is a prefix of its saved copy.
          (part.text?.trim() && other.type === part.type && other.text?.trim().startsWith(part.text.trim())),
      ),
  );
}

export async function answerApproval(runId: string, { event, allow, message, ...decision }: SessionToolDecision) {
  if (!event.approvalId) throw new Error("This tool is not waiting for an answer.");
  const response = await request(
    `${RUNS}/${encodeURIComponent(runId)}/approvals/${encodeURIComponent(event.approvalId)}`,
    {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(approvalDecisionBody({ approved: allow, ...(message ? { reason: message } : {}), decision })),
    },
  );
  if (!response.ok) throw new Error((await response.text()).trim() || `The answer failed with ${response.status}`);
}

async function getJSON<T>(url: string): Promise<T> {
  const response = await request(url, { headers: { Accept: "application/json" } });
  if (!response.ok) throw new Error((await response.text()).trim() || `Request failed with ${response.status}`);
  return (await response.json()) as T;
}

async function request(url: string, init: RequestInit) {
  try {
    return await fetch(url, init);
  } catch (error) {
    if (error instanceof TypeError) {
      throw new Error("The captain command has exited, so this can no longer be loaded.");
    }
    throw error;
  }
}

/** The run ids in the page's path: `/run/<id>`, or `/run/<id>,<id>` for a comparison. */
export function runIdsFromPath(pathname: string): string[] {
  const rest = pathname.replace(/^\/run\/?/, "").split("/")[0] ?? "";
  return rest.split(",").filter(Boolean).map(decodeURIComponent);
}

export const runPath = (ids: string[]) => `/run/${ids.map(encodeURIComponent).join(",")}`;

/** The prompt's own checkout, from its frontmatter. */
export function declaredWorktree(detail: PromptDetail | undefined) {
  return worktreeChoice(detail?.run.spec);
}

/**
 * What a prompt's form starts from: its own runtime, overridden by the command
 * line's. `previous` is what was on screen before the prompt was switched: only
 * the place it was to work in is kept, and the command line's variables were for
 * the prompt it named.
 */
export function startingValue(detail: PromptDetail, seed: RunSeed, previous?: AIPromptRunValue): AIPromptRunValue {
  const defaults = initialPromptDetailState(detail).runRequest;
  const declared = detail.run.spec;
  const runtimes = seed.runtimes?.length ? seed.runtimes : detail.run.runtimes;
  const value: AIPromptRunValue = {
    ...defaults,
    variables: { ...defaults.variables, ...(previous ? {} : seed.variables) },
    spec: {
      ...(declared?.model ? { model: declared.model } : {}),
      ...(declared?.mode ? { mode: declared.mode } : {}),
      ...(declared?.effort ? { effort: declared.effort } : {}),
      ...seed.spec,
      ...(previous?.spec?.setup ? { setup: previous.spec.setup } : {}),
    },
    ...(seed.presets ? { presets: seed.presets } : {}),
    ...(runtimes?.length ? { runtimes } : {}),
  };
  if (previous) return { ...value, spec: withoutOneOffText(value.spec) };
  if (value.spec?.setup?.checkout || value.spec?.sessionId || seed.place.gitUnavailable) return value;
  // Uncommitted work is the user's: the agent gets a tree of its own beside it.
  const worktree = isScratchPrompt(detail) ? undefined : declaredWorktree(detail);
  if (!worktree && (seed.place.dirty === 0 || detail.run.spec?.setup?.checkout)) return value;
  const choice = worktree ?? { base: "", prefix: "captain", carryUncommitted: false };
  return { ...value, spec: withNewWorktree(value.spec, seed.place.directory, choice) };
}

function withoutOneOffText(spec: AIPromptRunValue["spec"]): AIPromptRunValue["spec"] {
  if (!spec?.prompt?.user) return spec;
  const { user: _user, ...prompt } = spec.prompt;
  return { ...spec, prompt };
}

/** The request to run: a prompt that declares a worktree needs an explicit "none" to run without one. */
export function runBody(value: AIPromptRunValue, detail: PromptDetail): Record<string, unknown> {
  if (!declaredWorktree(detail) || worktreeChoice(value.spec)) return { ...value };
  return {
    ...value,
    spec: { ...value.spec, setup: { ...value.spec?.setup, checkout: { worktree: { mode: "none" } } } },
  };
}

export function runPhase(
  stream: Pick<PromptRunStreamState, "status" | "summary" | "error" | "chatState" | "messages" | "refusal">,
  serverGone: boolean,
): RunPhase {
  if (stream.refusal?.notFound) return "missing";
  if (stream.status === "done") return "finished";
  if (stream.status === "error") return (stream.summary?.error ?? stream.error) === "stopped" ? "stopped" : "failed";
  if (serverGone) return "disconnected";
  if (stream.chatState?.status === "idle") return "idle";
  return stream.messages.length === 0 && (stream.chatState?.turn ?? 0) <= 1 ? "starting" : "running";
}

export function runWorkspace(frame: RunWorkspaceFrame | undefined, place: RunPlace): RunWorkspace {
  return {
    directory: frame?.directory ?? place.directory,
    ...(frame?.branch ? { branch: frame.branch } : {}),
    ...(frame?.base ? { base: { sha: frame.base, ...(frame.baseBranch ? { branch: frame.baseBranch } : {}) } } : {}),
    ...(frame?.worktree ? { worktree: frame.worktree } : {}),
  };
}

export function elapsedLabel(milliseconds: number) {
  const seconds = Math.max(0, Math.floor(milliseconds / 1000));
  const minutes = Math.floor(seconds / 60);
  if (minutes < 1) return `${seconds}s`;
  if (minutes < 60) return `${minutes}m ${seconds % 60}s`;
  return `${Math.floor(minutes / 60)}h ${minutes % 60}m`;
}

const usable = (mode: RuntimeCatalogFamily["modes"][number]) =>
  !mode.disabled && (mode.availability?.state ?? "available") === "available";

const familiesOf = (catalog: RuntimeCatalogFamily[], provider?: string) =>
  provider ? catalog.filter((family) => family.provider === provider) : catalog;

/** Why `mode` cannot run here on `provider`, or on any when it is unknown. */
export function unavailableMode(mode: string | undefined, catalog: RuntimeCatalogFamily[], provider?: string) {
  const entries = familiesOf(catalog, provider).flatMap((family) => family.modes.filter((entry) => entry.mode === mode));
  if (!mode || entries.some(usable)) return undefined;
  const why = entries[0]?.availability;
  return [`This run asks for ${mode} mode, which is not available here.`, why?.reason, why?.remediation].filter(Boolean).join(" ");
}

/**
 * `value` with every mode that cannot run here replaced by one of its provider's
 * that can, and why. Undefined when nothing can run at all.
 */
export function withAvailableModes(
  value: AIPromptRunValue,
  catalog: RuntimeCatalogFamily[],
  providerOf: (model?: string) => string | undefined = () => undefined,
): { value: AIPromptRunValue; notices: string[] } | undefined {
  const fallback = catalog.flatMap((family) => family.modes).find(usable)?.mode;
  if (!fallback) return undefined;
  const notices = new Set<string>();
  const available = <T extends { model?: string; mode?: string }>(runtime: T): T => {
    const provider = providerOf(runtime.model);
    const why = unavailableMode(runtime.mode, catalog, provider);
    if (!why) return runtime;
    const family = familiesOf(catalog, provider).find((entry) => entry.modes.some((candidate) => candidate.mode === runtime.mode));
    // API mode has no agent tools and its own billing, so another local mode comes first.
    const candidates = family?.modes.filter(usable) ?? [];
    // A model cannot run on another provider's mode, so one with none left keeps its own.
    const replacement =
      (candidates.find((entry) => entry.mode !== "api") ?? candidates[0])?.mode ?? (provider ? undefined : fallback);
    if (!replacement) return runtime;
    notices.add(`${why} Using ${replacement} mode instead.`);
    return { ...runtime, mode: replacement };
  };
  return {
    value: {
      ...value,
      ...(value.spec ? { spec: available(value.spec) } : {}),
      ...(value.runtimes ? { runtimes: value.runtimes.map(available) } : {}),
    },
    notices: [...notices],
  };
}
