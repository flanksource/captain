import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { usePromptRunStream } from "./usePromptRunStream";
import type { VerifyReport } from "../types/verifyReport";

const useEventSourceMock = vi.hoisted(() => vi.fn());

vi.mock("./useEventSource", () => ({
  useEventSource: useEventSourceMock,
}));

function verifyReport(overrides: Partial<VerifyReport> = {}): VerifyReport {
  return {
    kind: "fixture",
    name: "acceptance",
    ran: true,
    passed: false,
    iteration: 1,
    summary: {
      total: 5,
      passed: 3,
      failed: 0,
      warned: 0,
      skipped: 0,
      pending: 2,
      running: 0,
      timedout: 0,
    },
    state: "running",
    ...overrides,
  };
}

function lastOptions() {
  const calls = useEventSourceMock.mock.calls;
  return calls[calls.length - 1]?.[1];
}

function lastOnEvent() {
  return lastOptions().onEvent;
}

/** The browser gave up on the stream, and reading the run answers `response`. */
async function refuse(response: Response) {
  const fetch = vi.fn().mockResolvedValue(response);
  vi.stubGlobal("fetch", fetch);
  await act(async () => lastOptions().onStatus("closed"));
  return fetch;
}

describe("usePromptRunStream with a refused stream", () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("ends a run the server does not know as not found", async () => {
    const { result } = renderHook(() => usePromptRunStream("run-gone"));

    const fetch = await refuse(new Response("unknown run\n", { status: 404 }));

    expect(fetch).toHaveBeenCalledExactlyOnceWith("/api/captain/prompt/runs/run-gone");
    expect(result.current).toMatchObject({
      status: "error",
      error: "This run was not found.",
      refusal: { notFound: true, message: "This run was not found." },
    });
    expect(lastOptions().enabled).toBe(false);
  });

  it.each([
    [new Response("streaming unsupported\n", { status: 500 }), "Could not open this run's event stream: HTTP 500 streaming unsupported. Retrying."],
    [new Response("{}", { status: 200 }), "The server refused this run's event stream. Retrying."],
    [new Response("", { status: 500 }), "Could not open this run's event stream: HTTP 500. Retrying."],
  ])("reports any other refusal and retries without failing the run (%#)", async (response, message) => {
    vi.useFakeTimers();
    const { result } = renderHook(() => usePromptRunStream("run-live"));
    act(() => lastOnEvent()("run", JSON.stringify({ runId: "run-live", status: "running" })));

    await refuse(response);

    expect(result.current).toMatchObject({ status: "connecting", error: message, refusal: { notFound: false, message } });
    expect(lastOptions().enabled).toBe(false);

    act(() => vi.advanceTimersByTime(3000));
    expect(lastOptions().enabled).toBe(true);

    act(() => lastOnEvent()("run", JSON.stringify({ runId: "run-live", status: "running" })));
    expect(result.current.error).toBeUndefined();
    expect(result.current.refusal).toBeUndefined();
  });

  it("ignores a connection the browser is still retrying", async () => {
    const fetch = vi.fn();
    vi.stubGlobal("fetch", fetch);
    const { result } = renderHook(() => usePromptRunStream("run-live"));

    await act(async () => lastOptions().onStatus("reconnecting"));

    expect(fetch).not.toHaveBeenCalled();
    expect(result.current.status).toBe("connecting");
  });
});

describe("usePromptRunStream", () => {
  it("retains the terminal failure summary from the error event", () => {
    const { result } = renderHook(() => usePromptRunStream("run-4a82"));
    const onEvent = lastOnEvent();

    act(() => {
      onEvent(
        "error",
        JSON.stringify({
          runId: "run-4a82",
          sessionId: "session-91bd",
          model: "claude-sonnet-5",
          provider: "anthropic",
          mode: "api",
          success: false,
          error: "provider rejected the request",
        }),
      );
    });

    expect(result.current).toEqual({
      messages: [],
      summary: {
        runId: "run-4a82",
        sessionId: "session-91bd",
        model: "claude-sonnet-5",
        provider: "anthropic",
        mode: "api",
        success: false,
        error: "provider rejected the request",
      },
      status: "error",
      error: "provider rejected the request",
      run: undefined,
      chatState: undefined,
      verify: null,
    });
  });

  it("keeps a successful terminal summary when the EventSource closes", () => {
    const { result } = renderHook(() => usePromptRunStream("run-success-1"));
    const onEvent = lastOnEvent();
    const summary = {
      runId: "run-success-1",
      model: "gemini-3.8-flash",
      provider: "google",
      mode: "api",
      success: true,
    };

    act(() => {
      onEvent("done", JSON.stringify(summary));
      onEvent("error", "");
    });

    expect(result.current).toMatchObject({
      summary,
      status: "done",
      error: undefined,
    });
  });

  it("keeps the latest verify snapshot, ending on the done verdict", () => {
    const { result } = renderHook(() => usePromptRunStream("run-verify-1"));
    const onEvent = lastOnEvent();

    const first = verifyReport({ summary: { ...verifyReport().summary, passed: 1, pending: 4 } });
    const second = verifyReport({ summary: { ...verifyReport().summary, passed: 3, pending: 2 } });
    const verdict = verifyReport({
      passed: true,
      state: "passed",
      summary: { ...verifyReport().summary, passed: 5, pending: 0 },
    });

    act(() => {
      onEvent("verify", JSON.stringify({ report: first, done: false }));
    });
    expect(result.current.verify).toEqual({ report: first, done: false });

    act(() => {
      onEvent("verify", JSON.stringify({ report: second, done: false }));
    });
    expect(result.current.verify).toEqual({ report: second, done: false });

    act(() => {
      onEvent("verify", JSON.stringify({ report: verdict, done: true }));
    });
    expect(result.current.verify).toEqual({ report: verdict, done: true });
  });

  it("resets verify to null when a frame reports no report", () => {
    const { result } = renderHook(() => usePromptRunStream("run-verify-2"));
    const onEvent = lastOnEvent();

    act(() => {
      onEvent(
        "verify",
        JSON.stringify({ report: verifyReport(), done: false }),
      );
    });
    expect(result.current.verify?.report).not.toBeNull();

    act(() => {
      onEvent("verify", JSON.stringify({ report: null, done: false }));
    });
    expect(result.current.verify).toEqual({ report: null, done: false });
  });

  it("clears verify and surfaces an error on a malformed frame, without swallowing it", () => {
    const { result } = renderHook(() => usePromptRunStream("run-verify-3"));
    const onEvent = lastOnEvent();

    act(() => {
      onEvent(
        "verify",
        JSON.stringify({ report: verifyReport(), done: false }),
      );
    });
    expect(result.current.verify?.report).not.toBeNull();

    expect(() =>
      act(() => {
        onEvent(
          "verify",
          JSON.stringify({
            report: { ...verifyReport(), state: "bogus" },
            done: false,
          }),
        );
      }),
    ).not.toThrow();

    expect(result.current.verify).toBeNull();
    expect(result.current.error).toMatch(/verify/);
    expect(result.current.error).toMatch(/state/);
  });

  it("preserves the data-verify part on a verdict transcript message", () => {
    const { result } = renderHook(() => usePromptRunStream("run-verify-4"));
    const onEvent = lastOnEvent();
    const report = verifyReport({ passed: true, state: "passed" });

    act(() => {
      onEvent(
        "entry",
        JSON.stringify({
          id: "msg-1",
          role: "verified",
          parts: [
            { type: "text", text: "verified: acceptance" },
            { type: "data-verify", data: report },
          ],
        }),
      );
    });

    expect(result.current.messages).toHaveLength(1);
    expect(result.current.messages[0]?.parts[1]).toEqual({
      type: "data-verify",
      data: report,
    });
  });
});
