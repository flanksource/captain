import { useCallback, useRef } from "react";
import {
  useQueryClient,
  type InfiniteData,
  type QueryClient,
  type Query,
} from "@tanstack/react-query";
import { useEventSource } from "./useEventSource";

import type { SessionGetResult, SessionListResult } from "../sessionData";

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

/**
 * changedSessionId is the Captain session id a cache change names. The
 * collection's change key is "<scope>/<id>", both URL-encoded; session caches
 * use the empty scope.
 */
export function changedSessionId(data: string): string | undefined {
  const change = JSON.parse(data) as { key?: unknown };
  if (typeof change.key !== "string") {
    throw new Error(`session cache change has no key: ${data}`);
  }
  const slash = change.key.indexOf("/");
  return decodeURIComponent(change.key.slice(slash + 1)) || undefined;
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

export function invalidateSessionView(
  client: QueryClient,
  event: string,
  data: string,
) {
  if (event === "reset") {
    void client.invalidateQueries({ queryKey: ["session"] });
    return;
  }
  const id = changedSessionId(data);
  if (!id) return;
  const title = (JSON.parse(data) as { data?: { title?: unknown } }).data
    ?.title;
  if (typeof title === "string") updateTitle(client, id, title);
  void client.invalidateQueries({
    predicate: (query) => sessionQueryNames(query, id),
  });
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

  const onChange = useCallback(
    (event: string, data: string) => {
      invalidateSessionView(client, event, data);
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
