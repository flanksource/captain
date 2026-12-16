import { act, renderHook } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
  SESSION_CHANGES_URL,
  changedSessionId,
  useSessionCacheChanges,
} from "./useSessionCacheChanges";

class MockEventSource {
  static instances: MockEventSource[] = [];
  onopen: (() => void) | null = null;
  onmessage: ((event: MessageEvent) => void) | null = null;
  onerror: (() => void) | null = null;
  private readonly listeners = new Map<
    string,
    Set<(event: MessageEvent) => void>
  >();

  constructor(readonly url: string) {
    MockEventSource.instances.push(this);
  }

  addEventListener(name: string, handler: EventListener) {
    const set = this.listeners.get(name) ?? new Set();
    set.add(handler as (event: MessageEvent) => void);
    this.listeners.set(name, set);
  }

  removeEventListener(name: string, handler: EventListener) {
    this.listeners.get(name)?.delete(handler as (event: MessageEvent) => void);
  }

  close() {}

  emit(name: string, data: string) {
    for (const handler of this.listeners.get(name) ?? []) {
      handler({ data } as MessageEvent);
    }
  }

  static at(url: string): MockEventSource {
    const source = MockEventSource.instances.find(
      (instance) => instance.url === url,
    );
    if (!source) throw new Error(`no EventSource opened for ${url}`);
    return source;
  }
}

const OPEN_ID = "0b6f7e1c-1111-4c3e-9d2a-000000000001";
const OTHER_ID = "0b6f7e1c-1111-4c3e-9d2a-000000000002";
const PROVIDER_ID = "provider-session-for-open-id";

function change(kind: string, id: string) {
  return JSON.stringify({
    kind,
    key: `/${id}`,
    revision: "3",
    at: "2026-12-10T10:00:00Z",
  });
}

describe("useSessionCacheChanges", () => {
  let originalEventSource: typeof EventSource | undefined;
  let client: QueryClient;

  beforeEach(() => {
    vi.useFakeTimers();
    originalEventSource = globalThis.EventSource;
    MockEventSource.instances = [];
    globalThis.EventSource = MockEventSource as unknown as typeof EventSource;
    client = new QueryClient();
    // The open session is routed by its provider id; its data names the Captain id.
    client.setQueryData(["session", PROVIDER_ID], {
      sessions: [{ captainId: OPEN_ID }],
    });
    client.setQueryData(["session", OTHER_ID], {
      sessions: [{ captainId: OTHER_ID }],
    });
    client.setQueryData(["sessions", "history"], { pages: [] });
    client.setQueryData(["palette-sessions", "title"], { sessions: [] });
    client.setQueryData(["sessions-dashboard", "all"], { sessions: [] });
  });

  afterEach(() => {
    vi.useRealTimers();
    globalThis.EventSource = originalEventSource as typeof EventSource;
  });

  const render = () =>
    renderHook(() => useSessionCacheChanges(), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    });
  const stale = (key: unknown[]) =>
    client.getQueryState(key)?.isInvalidated ?? false;

  it("updates the open title and paged rows before the list refresh", () => {
    const row = { key: OPEN_ID, title: "Before" };
    client.setQueryData(["sessions", "history"], {
      pages: [{ sessions: [row] }],
    });
    client.setQueryData(["session", PROVIDER_ID], {
      sessions: [
        {
          captainId: OPEN_ID,
          summary: row,
          detail: { title: "Before", messages: [1] },
        },
      ],
    });
    render();
    act(() =>
      MockEventSource.at(SESSION_CHANGES_URL).emit(
        "updated",
        JSON.stringify({ key: "/" + OPEN_ID, data: { title: "After" } }),
      ),
    );
    expect(client.getQueryData(["sessions", "history"])).toMatchObject({
      pages: [{ sessions: [{ title: "After" }] }],
    });
    expect(client.getQueryData(["session", PROVIDER_ID])).toMatchObject({
      sessions: [
        {
          summary: { title: "After" },
          detail: { title: "After", messages: [1] },
        },
      ],
    });
  });

  it("marks stale only the open session whose view changed", () => {
    render();
    act(() =>
      MockEventSource.at(SESSION_CHANGES_URL).emit(
        "updated",
        change("updated", OPEN_ID),
      ),
    );

    expect(stale(["session", PROVIDER_ID])).toBe(true);
    expect(stale(["session", OTHER_ID])).toBe(false);
    expect(stale(["sessions", "history"])).toBe(false);
  });

  it("marks the session lists stale once for a burst of row changes", () => {
    render();
    const rows = MockEventSource.at(SESSION_CHANGES_URL);
    const invalidate = vi.spyOn(client, "invalidateQueries");
    act(() => {
      rows.emit("added", change("added", OTHER_ID));
      rows.emit("updated", change("updated", OPEN_ID));
    });
    expect(stale(["sessions", "history"])).toBe(false);

    act(() => vi.advanceTimersByTime(1000));
    expect(stale(["sessions", "history"])).toBe(true);
    expect(stale(["sessions-dashboard", "all"])).toBe(true);
    expect(stale(["palette-sessions", "title"])).toBe(true);
    expect(
      invalidate.mock.calls.filter(([filters]) => filters?.queryKey),
    ).toHaveLength(4);
    expect(MockEventSource.instances).toHaveLength(1);
  });

  it("marks every open session stale when the server reset its changelog", () => {
    render();
    act(() =>
      MockEventSource.at(SESSION_CHANGES_URL).emit(
        "reset",
        "change cursor expired",
      ),
    );

    expect(stale(["session", PROVIDER_ID])).toBe(true);
    expect(stale(["session", OTHER_ID])).toBe(true);
  });
});

describe("changedSessionId", () => {
  it("decodes the id from a scoped, URL-encoded change key", () => {
    expect(
      changedSessionId(
        JSON.stringify({ key: `/${encodeURIComponent(OPEN_ID)}` }),
      ),
    ).toBe(OPEN_ID);
  });

  it("rejects a change without a key", () => {
    expect(() => changedSessionId("{}")).toThrow("has no key");
  });
});
