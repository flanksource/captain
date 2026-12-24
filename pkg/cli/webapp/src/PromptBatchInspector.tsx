import { memo, useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Button, Select } from "@flanksource/clicky-ui/components";
import {
  SessionChatComposer,
  SessionInspector,
  type UnifiedSessionInput,
} from "@flanksource/clicky-ui/ai";
import {
  usePromptRunStream,
  type PromptBatchHandle,
  type PromptBatchRunHandle,
  type PromptRunStreamState,
} from "./hooks/usePromptRunStream";
import { useSessionChat, mergeSessionMessages } from "./hooks/useSessionChat";
import { fetchSession } from "./sessionData";
import { sizeSessionTokens } from "./sessionTokens";
import {
  batchChatTargetState,
  batchChatTargets,
  batchSessionCollection,
  batchStreamRevision,
  promptBatchDisplay,
} from "./sessionCollection";

export function PromptBatchInspector({
  handle,
  onEdit,
}: {
  handle: PromptBatchHandle;
  onEdit: () => void;
}) {
  const query = useQuery({
    queryKey: ["prompt-batch", handle.batchId],
    queryFn: () => fetchSession(handle.batchId),
  });
  const [streams, setStreams] = useState<Record<string, PromptRunStreamState>>(
    {},
  );
  const { refetch } = query;
  const revision = batchStreamRevision(handle, streams);
  const fetchedRevision = useRef(revision);
  useEffect(() => {
    if (fetchedRevision.current === revision) return;
    fetchedRevision.current = revision;
    void refetch();
  }, [refetch, revision]);
  const updateStream = useCallback(
    (runID: string, state: PromptRunStreamState) =>
      setStreams((current) =>
        current[runID] === state ? current : { ...current, [runID]: state },
      ),
    [],
  );
  const liveSessions = useMemo(() => {
    const sessions = new Map<string, UnifiedSessionInput>();
    const savedSessions = new Map(
      query.data?.sessions.map((item) => [item.captainId, item.detail]) ?? [],
    );
    for (const run of handle.runs) {
      const stream = streams[run.runId];
      if (!stream) continue;
      const saved = savedSessions.get(run.sessionId);
      sessions.set(run.sessionId, {
        ...saved,
        id: run.sessionId,
        source: saved?.source || "captain",
        title: run.selector || run.model || saved?.title,
        provider: run.provider || saved?.provider,
        modelMode: run.mode || saved?.modelMode,
        model: run.model || saved?.model,
        reasoningEffort: run.effort || saved?.reasoningEffort,
        messages: mergeSessionMessages(saved?.messages ?? [], stream.messages),
      });
    }
    return sessions;
  }, [handle.runs, query.data?.sessions, streams]);
  const collection = useMemo(
    () => batchSessionCollection(handle, query.data, liveSessions),
    [handle, liveSessions, query.data],
  );
  const targets = useMemo(() => batchChatTargets(handle), [handle]);
  const [targetID, setTargetID] = useState(targets[0]?.sessionId);
  const target =
    targets.find((candidate) => candidate.sessionId === targetID) ?? targets[0];
  const targetState = batchChatTargetState(query.data, target);
  const chat = useSessionChat({
    initialRunID: target?.runId,
    sessionID: target?.sessionId,
    initialCapabilities: targetState?.capabilities ?? target?.capabilities,
    initialState: targetState,
    onTerminal: async () => {
      await query.refetch();
    },
    transcript: query.data?.sessions.find(
      (item) => item.captainId === target?.sessionId,
    )?.detail?.messages,
  });

  useEffect(() => {
    if (target && target.sessionId !== targetID) setTargetID(target.sessionId);
  }, [target, targetID]);

  return (
    <div className="flex h-full min-h-0 flex-col gap-density-3">
      {handle.runs.map((run) => (
        <BatchRunSubscription
          key={run.runId}
          run={run}
          onChange={updateStream}
        />
      ))}
      <div className="flex shrink-0 items-center justify-between gap-density-2">
        <div>
          <div className="text-sm font-semibold">{promptBatchDisplay(handle).title}</div>
          <div className="font-mono text-xs text-muted-foreground">
            {handle.batchId}
          </div>
        </div>
        <Button size="sm" variant="outline" onClick={onEdit}>
          Edit run
        </Button>
      </div>
      {query.error && (
        <div className="shrink-0 text-xs text-destructive">
          {errorMessage(query.error)}
        </div>
      )}
      <SessionInspector
        className="min-h-0 flex-1"
        session={collection}
        transcriptProps={{ defaultExpanded: false, sizeTokens: sizeSessionTokens }}
        renderSessionActions={(item) => {
          const run = handle.runs.find(
            (candidate) => candidate.sessionId === item.id,
          );
          return run ? <StopSessionAction runID={run.runId} /> : undefined;
        }}
        {...(target
          ? {
              composer: (
                <SessionChatComposer
                  status={chat.chatState.status}
                  capabilities={chat.capabilities}
                  queued={chat.chatState.queued}
                  error={chat.actionError}
                  onSubmit={chat.send}
                  onInterrupt={chat.interrupt}
                  inputAccessory={
                    <div className="w-40 shrink-0" title="Chat target">
                      <Select
                        aria-label="Chat target"
                        value={target.sessionId}
                        options={targets.map((candidate) => ({
                          value: candidate.sessionId,
                          label: chatTargetLabel(candidate),
                        }))}
                        className="h-8 truncate text-xs"
                        onChange={(event) => setTargetID(event.target.value)}
                      />
                    </div>
                  }
                />
              ),
            }
          : {})}
      />
    </div>
  );
}

function chatTargetLabel(target: PromptBatchRunHandle) {
  const model = target.model || target.selector || target.sessionId;
  return target.effort ? `${model}:${target.effort}` : model;
}

const BatchRunSubscription = memo(function BatchRunSubscription({
  run,
  onChange,
}: {
  run: PromptBatchRunHandle;
  onChange: (runID: string, state: PromptRunStreamState) => void;
}) {
  usePromptRunStream(run.runId, undefined, onChange);
  return null;
});

function StopSessionAction({ runID }: { runID: string }) {
  const [stopping, setStopping] = useState(false);
  const [error, setError] = useState<string>();
  return (
    <div className="flex items-center gap-density-1">
      {error && <span className="text-xs text-destructive">{error}</span>}
      <Button
        size="sm"
        variant="ghost"
        disabled={stopping}
        onClick={async () => {
          setStopping(true);
          setError(undefined);
          try {
            const response = await fetch(
              `/api/captain/prompt/runs/${encodeURIComponent(runID)}/stop`,
              {
                method: "POST",
                headers: { "Content-Type": "application/json" },
                body: "{}",
              },
            );
            if (!response.ok)
              throw new Error((await response.text()) || "stop failed");
          } catch (cause) {
            setError(errorMessage(cause));
          } finally {
            setStopping(false);
          }
        }}
      >
        {stopping ? "Stopping…" : "Stop"}
      </Button>
    </div>
  );
}

function errorMessage(error: unknown) {
  return error instanceof Error ? error.message : String(error);
}
