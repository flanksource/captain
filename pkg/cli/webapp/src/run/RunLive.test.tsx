import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { ThemeProvider } from "@flanksource/clicky-ui/hooks";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { PLACE } from "./fixtures";
import { RunLive } from "./RunLive";

/** jsdom has no EventSource; this one is driven by the test. */
class MockEventSource {
  static instances: MockEventSource[] = [];
  static readonly CONNECTING = 0;
  static readonly CLOSED = 2;
  onopen: (() => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onerror: ((event: Event) => void) | null = null;
  readyState = 0;
  private readonly listeners = new Map<string, (event: MessageEvent) => void>();

  constructor(readonly url: string) {
    MockEventSource.instances.push(this);
  }

  addEventListener(name: string, handler: EventListener) {
    this.listeners.set(name, handler as (event: MessageEvent) => void);
  }

  removeEventListener(name: string) {
    this.listeners.delete(name);
  }

  close() {}

  emit(name: string, data: unknown) {
    this.listeners.get(name)?.({ type: name, data: JSON.stringify(data) } as MessageEvent);
  }

  fail(readyState: number) {
    this.readyState = readyState;
    const event = new Event("error");
    this.onerror?.(event);
    this.listeners.get("error")?.(event as MessageEvent);
  }
}

const source = () => MockEventSource.instances[MockEventSource.instances.length - 1]!;

function follow(run: Response) {
  const fetch = vi.fn(async (url: string) => (url === "/health" ? new Response("ok") : run.clone()));
  vi.stubGlobal("fetch", fetch);
  const onNewRun = vi.fn();
  render(
    <QueryClientProvider client={new QueryClient()}>
      <RunLive runIds={["run-1"]} seed={{ place: PLACE, branches: [], exitMode: "result" }} onNewRun={onNewRun} />
    </QueryClientProvider>,
    { wrapper: ThemeProvider },
  );
  return { onNewRun, fetch };
}

describe("RunLive", () => {
  beforeEach(() => {
    MockEventSource.instances = [];
    vi.stubGlobal("EventSource", MockEventSource);
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("says an unknown run was not found and offers a new one", async () => {
    const { onNewRun } = follow(new Response("unknown run\n", { status: 404 }));

    await act(async () => source().fail(MockEventSource.CLOSED));

    expect(screen.getByText("This run was not found.")).toBeInTheDocument();
    expect(screen.queryByText(/Run failed/)).not.toBeInTheDocument();
    expect(screen.queryByText(/Preparing the/)).not.toBeInTheDocument();
    expect(screen.queryByText("This checkout")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "New run" }));
    expect(onNewRun).toHaveBeenCalledOnce();
  });

  it("keeps following a run whose connection dropped", () => {
    const { fetch } = follow(new Response("{}"));
    act(() => source().emit("run", { runId: "run-1", status: "running", name: "review" }));

    act(() => source().fail(MockEventSource.CONNECTING));

    expect(screen.queryByText(/failed/i)).not.toBeInTheDocument();
    expect(screen.queryByText("This run was not found.")).not.toBeInTheDocument();
    expect(fetch).not.toHaveBeenCalledWith("/api/captain/prompt/runs/run-1");
    expect(MockEventSource.instances).toHaveLength(1);
  });

  it("reports another refusal for what it is while it retries", async () => {
    follow(new Response("proxy is down", { status: 502 }));

    await act(async () => source().fail(MockEventSource.CLOSED));

    expect(screen.getByText("Could not open this run's event stream: HTTP 502 proxy is down. Retrying.")).toBeInTheDocument();
    expect(screen.queryByText(/Run failed/)).not.toBeInTheDocument();
  });

  it("says so when the server no longer has a run it was showing", async () => {
    follow(new Response("unknown run\n", { status: 404 }));
    act(() => source().emit("run", { runId: "run-1", status: "running", prompt: "Review it" }));

    await act(async () => source().fail(MockEventSource.CLOSED));

    expect(screen.getByText("This run was not found.")).toBeInTheDocument();
    expect(screen.getByText("The server no longer has this run, so this page no longer updates.")).toBeInTheDocument();
  });

  it("reports an exited command, not the refusal before it", async () => {
    vi.useFakeTimers();
    const { fetch } = follow(new Response("proxy is down", { status: 502 }));
    await act(async () => source().fail(MockEventSource.CLOSED));
    fetch.mockRejectedValue(new TypeError("Failed to fetch"));

    await act(async () => vi.advanceTimersByTimeAsync(6000));

    expect(screen.getByText("The captain command has exited. This page no longer updates.")).toBeInTheDocument();
    expect(screen.queryByText(/HTTP 502/)).not.toBeInTheDocument();
  });
});
