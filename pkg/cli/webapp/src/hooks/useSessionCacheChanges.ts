import { useCallback, useEffect, useRef } from "react";
import {
  useQueryClient,
  type InfiniteData,
  type QueryClient,
  type Query,
} from "@tanstack/react-query";
import { useEventSource } from "./useEventSource";

import type { SessionGetResult, SessionListResult, SessionRecord } from "../sessionData";

export const SESSION_CHANGES_URL = "/api/v1/sessions/changes";

/** The session-list query keys a row change makes stale. */
export const SESSION_LIST_QUERY_KEYS = [
  "sessions",
  "sessions-dashboard",
  "sessions-throughput",
  "palette-sessions",
];

const CHANGE_EVENTS = ["added", "updated", "removed", "reset"];
const LIST_THROTTLE_MS = 1000;

/** Session change keys use the empty scope for general updates and `title` for title updates. */
export function sessionChange(data: string) {
  const change = JSON.parse(data) as { key?: unknown };
  if (typeof change.key !== "string") {
    throw new Error(`session cache change has no key: ${data}`);
  }
  const slash = change.key.indexOf("/");
  return {
    id: decodeURIComponent(change.key.slice(slash + 1)) || undefined,
    titleChanged: change.key.startsWith("title/"),
  };
}

/** sessionQueryNames reports whether a ["session", id] query shows id. */
function sessionQueryNames(query: Query, id: string): boolean {
  if (query.queryKey[0] !== "session") return false;
  if (query.queryKey[1] === id) return true;
  const data = query.state.data as
    { sessions?: Array<{ captainId?: string }> } | undefined;
  return data?.sessions?.some((session) => session.captainId === id) ?? false;
}

function updateTitle(client: QueryClient, id: string, title: string) {
  const updatePage = (page: SessionListResult) => ({
    ...page,
    sessions: page.sessions.map((row) =>
      row.key === id ? { ...row, title } : row,
    ),
  });
  for (const key of ["sessions", "sessions-dashboard", "palette-sessions"]) {
    client.setQueriesData<SessionListResult | InfiniteData<SessionListResult>>(
      { queryKey: [key] },
      (current) => {
        if (!current) return current;
        return "pages" in current
          ? { ...current, pages: current.pages.map(updatePage) }
          : updatePage(current);
      },
    );
  }
  client.setQueriesData<SessionGetResult>(
    { predicate: (q) => sessionQueryNames(q, id) },
    (current) =>
      current && {
        ...current,
        sessions: current.sessions.map((item) =>
          item.captainId === id
            ? {
                ...item,
                summary: { ...item.summary, title },
                detail: item.detail && { ...item.detail, title },
              }
            : item,
        ),
      },
  );
  window.dispatchEvent(
    new CustomEvent("clicky:session-title", { detail: { id, title } }),
  );
}

async function refreshTitle(client: QueryClient, id: string, signal: AbortSignal) {
  const response = await fetch(
    `/api/captain/cache/session-rows/${encodeURIComponent(id)}`,
    { signal },
  );
  if (response.status === 404) return;
  if (!response.ok) throw new Error(`Failed to load session ${id}: HTTP ${response.status}`);
  const row = (await response.json()) as SessionRecord;
  if (!signal.aborted && row.title !== undefined) updateTitle(client, id, row.title);
}

export function invalidateSessionLists(client: QueryClient) {
  for (const key of SESSION_LIST_QUERY_KEYS) {
    void client.invalidateQueries({ queryKey: [key] });
  }
}

export function useSessionCacheChanges(enabled = true) {
  const client = useQueryClient();
  const pendingList = useRef<ReturnType<typeof setTimeout> | undefined>(
    undefined,
  );
  const titleRequests = useRef(new Map<string, AbortController>());
  useEffect(() => {
    const requests = titleRequests.current;
    return () => {
      for (const request of requests.values()) request.abort();
      requests.clear();
      clearTimeout(pendingList.current);
      pendingList.current = undefined;
    };
  }, [enabled]);

  const onChange = useCallback(
    (event: string, data: string) => {
      if (event === "reset") {
        void client.invalidateQueries({ queryKey: ["session"] });
      } else {
        const { id, titleChanged } = sessionChange(data);
        if (id) {
          const invalidateView = () => client.invalidateQueries({
            predicate: (query) => sessionQueryNames(query, id),
          });
          if (titleChanged) {
            const requests = titleRequests.current;
            requests.get(id)?.abort();
            const request = new AbortController();
            requests.set(id, request);
            void refreshTitle(client, id, request.signal)
              .catch((error: unknown) => {
                if (!request.signal.aborted) console.error(error);
              })
              .finally(() => {
                if (requests.get(id) !== request) return;
                requests.delete(id);
                void invalidateView();
              });
          } else {
            void invalidateView();
          }
        }
      }
      if (pendingList.current !== undefined) return;
      pendingList.current = setTimeout(() => {
        pendingList.current = undefined;
        invalidateSessionLists(client);
      }, LIST_THROTTLE_MS);
    },
    [client],
  );
  const onError = useCallback((event: string, message: string) => {
    console.error(`session cache change ${event}: ${message}`);
  }, []);

  useEventSource(SESSION_CHANGES_URL, {
    enabled,
    events: CHANGE_EVENTS,
    onEvent: onChange,
    onError,
  });
}
