import { memo, useCallback, useEffect, useMemo, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import type { UnifiedSessionInput } from "@flanksource/clicky-ui/ai";
import { usePromptRunStream, type PromptRunStreamState } from "../hooks/usePromptRunStream";
import { useSessionChat } from "../hooks/useSessionChat";
import { errorMessage } from "../promptWorkbenchApi";
import { fetchSession } from "../sessionData";
import { useResolveApproval } from "../SessionDetail";
import { useWhoamiCatalog } from "../whoamiCatalog";
import { CompareColumns, useSideBySide } from "./CompareLayout";
import { ModelSwitch, switchableModels } from "./ModelSwitch";
import { RunMonitor, type RunMember } from "./RunMonitor";
import {
  answerApproval,
  elapsedLabel,
  fetchRunDiff,
  fetchRunGit,
  finishRun,
  pendingTools,
  runPhase,
  runTranscript,
  runWorkspace,
  type RunSeed,
} from "./runApi";
import { isEnded, type RunGitView } from "./types";

const REFRESH_MS = 5000;
const HEALTH_MS = 3000;

/** The runs a page follows: one, or the members of a comparison. */
export function RunLive(props: { runIds: string[]; seed: RunSeed; onNewRun: () => void }) {
  const { runIds, seed, onNewRun } = props;
  if (!useSideBySide(runIds.length)) return <OneRunAtATime {...props} />;
  return (
    <CompareColumns ids={runIds}>
      {(id, index) => (
        <Run runId={id} seed={seed} onNewRun={onNewRun} column={{ index, last: index === runIds.length - 1 }} />
      )}
    </CompareColumns>
  );
}

function OneRunAtATime({ runIds, seed, onNewRun }: { runIds: string[]; seed: RunSeed; onNewRun: () => void }) {
  const [active, setActive] = useState(runIds[0]!);
  const [streams, setStreams] = useState<Record<string, PromptRunStreamState>>({});
  const update = useCallback(
    (id: string, state: PromptRunStreamState) => setStreams((current) => ({ ...current, [id]: state })),
    [],
  );
  const members = useMemo<RunMember[]>(
    () =>
      runIds.map((id, index) => {
        const stream = streams[id];
        return {
          id,
          label: stream?.run?.model ?? `Run ${index + 1}`,
          phase: stream ? runPhase(stream, false) : "starting",
        };
      }),
    [runIds, streams],
  );
  return (
    <>
      {runIds.length > 1 && runIds.map((id) => <MemberStream key={id} id={id} onChange={update} />)}
      <Run
        key={active}
        runId={active}
        seed={seed}
        onNewRun={onNewRun}
        members={members}
        onSelectMember={setActive}
      />
    </>
  );
}

const MemberStream = memo(function MemberStream({
  id,
  onChange,
}: {
  id: string;
  onChange: (id: string, state: PromptRunStreamState) => void;
}) {
  usePromptRunStream(id, undefined, onChange);
  return null;
});

function Run({
  runId,
  seed,
  onNewRun,
  members,
  onSelectMember,
  column,
}: {
  runId: string;
  seed: RunSeed;
  onNewRun: () => void;
  members?: RunMember[];
  onSelectMember?: (id: string) => void;
  /** Its place among the runs shown side by side. */
  column?: { index: number; last: boolean };
}) {
  const [actionError, setActionError] = useState<string>();
  const [sessionId, setSessionId] = useState<string>();
  const session = useQuery({
    queryKey: ["session", sessionId, 100],
    queryFn: () => fetchSession(sessionId!, { tail: 100 }),
    enabled: Boolean(sessionId),
    refetchInterval: (query) => (query.state.data ? false : REFRESH_MS),
  });
  const item = session.data?.sessions[0];
  const chat = useSessionChat({
    initialRunID: runId,
    sessionID: sessionId,
    initialCapabilities: item?.chat,
    initialState: item?.chatState,
    transcript: item?.detail?.messages,
    onTerminal: async () => {
      if (sessionId) await session.refetch();
    },
  });
  const liveSessionId = chat.run?.sessionId ?? chat.summary?.sessionId;
  useEffect(() => {
    if (liveSessionId) setSessionId(liveSessionId);
  }, [liveSessionId]);

  const over = chat.status === "done" || chat.status === "error";
  const phase = runPhase(chat, useServerGone(!over));
  const git = useRunGit(runId, chat, isEnded(phase));
  const elapsed = useElapsed(chat.run?.startedAt, isEnded(phase));
  const onResolveApproval = useResolveApproval(session.data?.sessions, session.refetch);

  const view = useMemo<UnifiedSessionInput>(() => {
    const messages = runTranscript(item?.detail?.messages, chat.messages, chat.run?.prompt);
    if (item?.detail) return { ...item.detail, messages };
    return {
      id: sessionId ?? runId,
      source: "captain",
      title: chat.run?.name,
      provider: chat.run?.provider,
      modelMode: chat.run?.mode,
      model: chat.run?.model,
      messages,
    };
  }, [chat.messages, chat.run, item?.detail, runId, sessionId]);

  const pending = useMemo(() => pendingTools(chat.approvals), [chat.approvals]);

  const act = (action: () => Promise<unknown>) => () => {
    setActionError(undefined);
    action().catch((error: unknown) => setActionError(errorMessage(error)));
  };
  const cost = chat.summary?.costUSD ?? chat.chatState.summary?.costUSD;
  const lost = phase === "missing" && view.messages?.length
    ? "The server no longer has this run, so this page no longer updates."
    : undefined;
  const endError = phase === "failed" ? (chat.summary?.error ?? chat.error) : lost;

  return (
    <RunMonitor
      run={{
        title: column ? (chat.run?.model ?? `Run ${column.index + 1}`) : (chat.run?.name ?? "Prompt run"),
        phase,
        ...(elapsed ? { elapsed } : {}),
        ...(cost === undefined ? {} : { costUSD: cost }),
      }}
      workspace={runWorkspace(chat.workspace, seed.place)}
      git={git}
      session={view}
      exitMode={seed.exitMode}
      activeMember={runId}
      {...(members ? { members } : {})}
      {...(onSelectMember ? { onSelectMember } : {})}
      showTheme={column?.last ?? true}
      onStop={() => void chat.stop()}
      {...(chat.run?.chat ? { onFinish: act(() => finishRun(runId)) } : {})}
      onNewRun={onNewRun}
      onResolveApproval={onResolveApproval}
      pendingTools={isEnded(phase) ? [] : pending}
      onDecision={(decision) => answerApproval(runId, decision)}
      loadDiff={(file) => fetchRunDiff(runId, { path: file.path })}
      loadCommitDiff={(commit) => fetchRunDiff(runId, { commit: commit.sha })}
      {...(endError ? { error: endError } : {})}
      {...(chat.refusal ? { notice: chat.refusal.message } : {})}
      {...(item?.providerSessionId
        ? { resumeCommand: `captain prompt run --resume ${item.providerSessionId} -p '…'` }
        : {})}
      {...(chat.run?.chat
        ? {
            chat: {
              status: chat.chatState.status,
              capabilities: chat.capabilities,
              queued: chat.chatState.queued,
              error: actionError ?? chat.actionError,
              onSubmit: chat.send,
              onInterrupt: chat.interrupt,
              permissionModes: chat.permissionModes,
              ...(chat.run.provider ? { permissionFamily: chat.run.provider } : {}),
              ...(chat.permissionMode ? { permissionMode: chat.permissionMode } : {}),
              ...(chat.canSetPermissionMode ? { onPermissionModeChange: chat.setPermissionMode } : {}),
              ...(chat.canSetModel
                ? {
                    inputAccessory: (
                      <LiveModelSwitch
                        model={chat.chatState.model ?? chat.run.model ?? ""}
                        provider={chat.run.provider}
                        mode={chat.run.mode}
                        disabled={chat.chatState.status !== "idle" && chat.chatState.status !== "running"}
                        onChange={(model) => void chat.setModel(model)}
                      />
                    ),
                  }
                : {}),
            },
          }
        : {})}
    />
  );
}

function LiveModelSwitch({
  provider,
  mode,
  ...props
}: {
  model: string;
  provider?: string;
  mode?: string;
  disabled: boolean;
  onChange: (model: string) => void;
}) {
  const catalog = useWhoamiCatalog();
  const options = useMemo(() => switchableModels(catalog.data?.models ?? [], provider, mode), [catalog.data, provider, mode]);
  return <ModelSwitch {...props} options={options} />;
}

/** The run's changes, reread as it works and once more when it ends. */
function useRunGit(runId: string, stream: PromptRunStreamState, ended: boolean): RunGitView {
  const frame = stream.workspace;
  const tracked = Boolean(frame && !frame.gitUnavailable && !frame.sandbox);
  const query = useQuery({
    queryKey: ["run-git", runId],
    queryFn: () => fetchRunGit(runId),
    enabled: tracked,
    refetchInterval: ended ? false : REFRESH_MS,
  });
  const { refetch } = query;
  const progress = `${stream.messages.length}:${stream.chatState?.status ?? ""}:${ended}`;
  useEffect(() => {
    if (tracked) void refetch();
  }, [progress, refetch, tracked]);

  if (frame?.sandbox) return { state: "sandbox", name: frame.sandbox };
  if (frame?.gitUnavailable) return { state: "unavailable", reason: frame.gitUnavailable };
  if (query.data) return { state: "ready", ...query.data };
  if (query.error) return { state: "error", message: errorMessage(query.error) };
  if (ended && !frame) return { state: "unavailable", reason: "The run ended before it reached its directory." };
  return { state: "loading" };
}

function useElapsed(startedAt: string | undefined, ended: boolean) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    setNow(Date.now());
    if (ended) return;
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [ended]);
  return startedAt ? elapsedLabel(now - Date.parse(startedAt)) : undefined;
}

/** An event stream retries for ever; two failed health checks say the command is gone. */
function useServerGone(watching: boolean) {
  const [failures, setFailures] = useState(0);
  const gone = failures >= 2;
  useEffect(() => {
    if (!watching || gone) return;
    const timer = setInterval(() => {
      fetch("/health").then(
        () => setFailures(0),
        () => setFailures((count) => count + 1),
      );
    }, HEALTH_MS);
    return () => clearInterval(timer);
  }, [gone, watching]);
  return gone;
}
