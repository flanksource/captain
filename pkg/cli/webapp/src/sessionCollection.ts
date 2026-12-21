import type {
  SessionCollectionInput,
  SessionCollectionItem,
  UnifiedSessionInput,
} from "@flanksource/clicky-ui/ai";
import type {
  PromptBatchHandle,
  PromptBatchRunHandle,
  PromptRunStreamState,
} from "./hooks/usePromptRunStream";
import type { SessionGetItem, SessionGetResult } from "./sessionData";

export function sessionResultCollection(
  result: SessionGetResult,
): SessionCollectionInput | undefined {
  const rootID = result.rootSessionId;
  if (!rootID) return undefined;
  const sessions = result.sessions.map(sessionCollectionItem);
  if (!sessions.some((item) => item.id === rootID)) return undefined;
  const guardians = new Set(
    result.sessions.filter(isCodexGuardianSession).map((item) => item.captainId),
  );
  return {
    kind: "session-collection",
    id: rootID,
    currentSessionId: rootID,
    // An empty default falls back to the root session's own turns.
    defaultSelectedSessionIds: directChildIDs(sessions, rootID).filter(
      (id) => !guardians.has(id),
    ),
    sessions,
  };
}

// Codex approval reviews run as guardian subagents: they record the
// codex-auto-review model, or only the "Guardian review" title before a turn lands.
function isCodexGuardianSession({ summary }: SessionGetItem) {
  return (
    summary.source === "codex" &&
    (summary.model === CODEX_AUTO_REVIEW_MODEL ||
      summary.title === "Guardian review")
  );
}

const CODEX_AUTO_REVIEW_MODEL = "codex-auto-review";

export function batchSessionCollection(
  handle: PromptBatchHandle,
  result?: SessionGetResult,
  liveSessions: ReadonlyMap<string, UnifiedSessionInput> = new Map(),
): SessionCollectionInput {
  const persisted = new Map(
    result?.sessions.map((item) => [item.captainId, item]) ?? [],
  );
  const root = persisted.get(handle.batchId);
  const { title, provider } = promptBatchDisplay(handle);
  const sessions: SessionCollectionItem[] = [
    root
      ? sessionCollectionItem(root)
      : {
          id: handle.batchId,
          label: title,
          status: handle.status,
          summary: { provider, status: handle.status },
          session: emptySession(handle.batchId, "captain", title),
        },
    ...handle.runs.map((run) => {
      const saved = persisted.get(run.sessionId);
      const item: SessionCollectionItem = saved
        ? sessionCollectionItem(saved)
        : {
            id: run.sessionId,
            parentId: handle.batchId,
            label: run.selector || run.model || run.sessionId,
            status: run.status,
            summary: {
              provider: run.provider,
              modelMode: run.mode,
              model: run.model,
              effort: run.effort,
              status: run.status,
            },
            session: emptySession(
              run.sessionId,
              "captain",
              run.selector || run.model,
            ),
          };
      const live = liveSessions.get(run.sessionId);
      return live ? { ...item, session: live } : item;
    }),
  ];
  return {
    kind: "session-collection",
    id: handle.batchId,
    currentSessionId: handle.batchId,
    defaultSelectedSessionIds: handle.runs.map((run) => run.sessionId),
    sessions,
  };
}

export function promptBatchDisplay(handle: PromptBatchHandle) {
  return handle.runs.some((run) => run.fanOutIndex !== undefined)
    ? { title: "Command fan-out", provider: "fan-out" }
    : { title: "Multi-model run", provider: "multi-model" };
}

export function batchChatTargets(handle: PromptBatchHandle) {
  return handle.runs.filter(
    (run) =>
      run.chat &&
      Boolean(
        run.capabilities?.steer ||
        run.capabilities?.followUp ||
        run.capabilities?.resume,
      ),
  );
}

/** Keys each run's lifecycle position on its SSE stream: the batch's saved
 *  sessions are refetched when it changes. Streamed entries are left out, as
 *  they already render live from the streams. */
export function batchStreamRevision(
  handle: PromptBatchHandle,
  streams: Readonly<Record<string, PromptRunStreamState>>,
) {
  return handle.runs
    .map((run) => {
      const stream = streams[run.runId];
      return [
        run.runId,
        stream?.status,
        stream?.run?.sessionId,
        stream?.chatState?.status,
        stream?.chatState?.turn,
      ].join(":");
    })
    .join("|");
}

export function batchChatTargetState(
  result: SessionGetResult | undefined,
  target: PromptBatchRunHandle | undefined,
) {
  if (!target) return undefined;
  return result?.sessions.find((item) => item.captainId === target.sessionId)
    ?.chatState;
}

function sessionCollectionItem(item: SessionGetItem): SessionCollectionItem {
  return {
    id: item.captainId,
    ...(item.parentSessionId ? { parentId: item.parentSessionId } : {}),
    label:
      item.summary.title ||
      item.summary.model ||
      item.summary.id ||
      item.captainId,
    status: item.summary.lifecycleStatus || item.summary.live?.status,
    summary: {
      provider: item.summary.provider || item.summary.source,
      modelMode: item.summary.modelMode,
      model: item.summary.model,
      effort: item.summary.reasoningEffort,
      status: item.summary.lifecycleStatus || item.summary.live?.status,
      updatedAt: item.summary.endedAt || item.summary.startedAt,
      cost: item.summary.costUsd,
    },
    session:
      item.detail ??
      emptySession(
        item.captainId,
        item.summary.source,
        item.summary.title || item.summary.model,
      ),
  };
}

function directChildIDs(sessions: SessionCollectionItem[], rootID: string) {
  const ids: string[] = [];
  for (const item of sessions) {
    if (item.parentId === rootID) ids.push(item.id);
  }
  return ids;
}

function emptySession(id: string, source: string, title?: string) {
  return {
    id,
    source,
    ...(title ? { title } : {}),
    messages: [],
  } satisfies UnifiedSessionInput;
}
