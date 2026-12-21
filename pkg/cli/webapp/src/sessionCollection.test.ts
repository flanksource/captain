import { describe, expect, it } from "vitest";
import type {
  ChatStateFrame,
  PromptBatchHandle,
  PromptRunStreamState,
} from "./hooks/usePromptRunStream";
import {
  batchChatTargetState,
  batchChatTargets,
  batchSessionCollection,
  batchStreamRevision,
  sessionResultCollection,
} from "./sessionCollection";

const HANDLE: PromptBatchHandle = {
  batchId: "batch-1",
  status: "running",
  total: 2,
  runs: [
    {
      runId: "run-1",
      sessionId: "session-1",
      selector: "codex-agent:gpt-5",
      status: "running",
      provider: "openai",
      mode: "agent",
      chat: true,
      capabilities: {
        interrupt: true,
        steer: true,
        followUp: true,
        resume: true,
        setPermissionMode: false,
      },
    },
    {
      runId: "run-2",
      sessionId: "session-2",
      selector: "gemini:gemini-2.5-flash",
      status: "running",
      provider: "google",
      mode: "cli",
      chat: false,
    },
  ],
};

describe("batch session collection", () => {
  it("identifies a command fan-out before the batch session has loaded", () => {
    const collection = batchSessionCollection({
      ...HANDLE,
      total: 1,
      runs: [{ runId: "run-1", sessionId: "session-1", status: "running", fanOutIndex: 1, selector: "item 1" }],
    });

    expect(collection.sessions).toMatchObject([
      { label: "Command fan-out", summary: { provider: "fan-out" } },
      { label: "item 1", parentId: "batch-1" },
    ]);
  });

  it("selects every direct model session by default", () => {
    const collection = batchSessionCollection(HANDLE);

    expect(collection.defaultSelectedSessionIds).toEqual([
      "session-1",
      "session-2",
    ]);
    expect(collection.sessions).toMatchObject([
      { id: "batch-1" },
      {
        id: "session-1",
        parentId: "batch-1",
        summary: { provider: "openai", modelMode: "agent" },
      },
      {
        id: "session-2",
        parentId: "batch-1",
        summary: { provider: "google", modelMode: "cli" },
      },
    ]);
  });

  it("offers chat only for direct children with chat capabilities", () => {
    expect(batchChatTargets(HANDLE).map((run) => run.sessionId)).toEqual([
      "session-1",
    ]);
  });

  describe("batch stream revision", () => {
    const capabilities = HANDLE.runs[0]!.capabilities!;
    const stream = (
      status: PromptRunStreamState["status"],
      chatState?: Partial<ChatStateFrame>,
      messages: PromptRunStreamState["messages"] = [],
    ): PromptRunStreamState => ({
      status,
      messages,
      verify: null,
      ...(chatState
        ? {
            chatState: {
              runId: "run-1",
              status: "running",
              turn: 1,
              capabilities,
              ...chatState,
            },
          }
        : {}),
    });
    const revision = (streams: Record<string, PromptRunStreamState>) =>
      batchStreamRevision(HANDLE, streams);

    it("is unchanged by streamed transcript entries", () => {
      expect(
        revision({ "run-1": stream("streaming", { turn: 1 }) }),
      ).toEqual(
        revision({
          "run-1": stream("streaming", { turn: 1 }, [
            { id: "m1", role: "assistant", parts: [{ type: "text", text: "hi" }] },
          ]),
        }),
      );
    });

    it.each([
      ["a run finishes", stream("done", { turn: 1 })],
      ["a chat turn advances", stream("streaming", { turn: 2 })],
      ["a chat goes idle", stream("streaming", { turn: 1, status: "idle" })],
    ])("changes when %s", (_, next) => {
      expect(revision({ "run-1": next })).not.toEqual(
        revision({ "run-1": stream("streaming", { turn: 1 }) }),
      );
    });

    it("changes when a second run's stream reports", () => {
      const first = { "run-1": stream("streaming", { turn: 1 }) };
      expect(
        revision({ ...first, "run-2": stream("error") }),
      ).not.toEqual(revision(first));
    });
  });

  it("leaves Codex guardian review sessions out of the default thread selection", () => {
    const item = (captainId: string, title: string, model?: string) => ({
      captainId,
      ...(captainId === "root" ? {} : { parentSessionId: "root" }),
      detailAvailable: false,
      summary: { key: captainId, id: captainId, source: "codex", title, model, toolCalls: 0, messages: 0 },
    });
    const collection = (...children: ReturnType<typeof item>[]) =>
      sessionResultCollection({
        rootSessionId: "root",
        total: children.length + 1,
        sessions: [item("root", "Root"), ...children],
      });

    expect(collection(item("guardian", "Guardian review"))?.defaultSelectedSessionIds).toEqual([]);
    expect(
      collection(
        item("auto", "Review", "codex-auto-review"),
        item("worker", "Worker"),
      )?.defaultSelectedSessionIds,
    ).toEqual(["worker"]);
  });

  it("hydrates a chat target from its polled child session state", () => {
    const state = {
      runId: "run-1",
      status: "idle" as const,
      turn: 1,
      capabilities: {
        interrupt: true,
        steer: false,
        followUp: true,
        resume: true,
        setPermissionMode: false,
      },
    };

    expect(
      batchChatTargetState(
        {
          rootSessionId: "batch-1",
          total: 2,
          sessions: [
            {
              captainId: "session-1",
              detailAvailable: false,
              summary: {
                key: "session-1",
                id: "provider-session-1",
                source: "codex",
                toolCalls: 0,
                messages: 0,
              },
              chatState: state,
            },
          ],
        },
        HANDLE.runs[0]!,
      ),
    ).toEqual(state);
  });
});
