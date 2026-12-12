import { useCallback, useRef } from "react";
import { useQueryClient, type QueryClient, type Query } from "@tanstack/react-query";
import { useEventSource } from "./useEventSource";

export const SESSION_VIEW_CHANGES_URL = "/api/captain/cache/session-views/changes";
export const SESSION_ROW_CHANGES_URL = "/api/captain/cache/session-rows/changes";

/** The session-list query keys a row change makes stale. */
export const SESSION_LIST_QUERY_KEYS = ["sessions", "sessions-dashboard", "sessions-throughput"];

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
  const data = query.state.data as { sessions?: Array<{ captainId?: string }> } | undefined;
  return data?.sessions?.some((session) => session.captainId === id) ?? false;
}

export function invalidateSessionView(client: QueryClient, event: string, data: string) {
  if (event === "reset") {
    void client.invalidateQueries({ queryKey: ["session"] });
    return;
  }
  const id = changedSessionId(data);
  if (!id) return;
  void client.invalidateQueries({ predicate: (query) => sessionQueryNames(query, id) });
}

export function invalidateSessionLists(client: QueryClient) {
  for (const key of SESSION_LIST_QUERY_KEYS) {
    void client.invalidateQueries({ queryKey: [key] });
  }
}

/**
 * useSessionCacheChanges follows the serve process's session cache
 * changelogs and marks the queries showing a changed session stale: the
 * open session when its view changes, and the session lists (throttled to
 * one refetch a second) when any list row changes. A changelog the server
 * trimmed past this client's cursor ("reset") invalidates everything it covers.
 */
export function useSessionCacheChanges(enabled = true) {
  const client = useQueryClient();
  const pendingList = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);

  const onViewChange = useCallback(
    (event: string, data: string) => invalidateSessionView(client, event, data),
    [client],
  );
  const onRowChange = useCallback(() => {
    if (pendingList.current !== undefined) return;
    pendingList.current = setTimeout(() => {
      pendingList.current = undefined;
      invalidateSessionLists(client);
    }, LIST_THROTTLE_MS);
  }, [client]);
  const onError = useCallback((event: string, message: string) => {
    console.error(`session cache change ${event}: ${message}`);
  }, []);

  useEventSource(SESSION_VIEW_CHANGES_URL, { enabled, events: CHANGE_EVENTS, onEvent: onViewChange, onError });
  useEventSource(SESSION_ROW_CHANGES_URL, { enabled, events: CHANGE_EVENTS, onEvent: onRowChange, onError });
}
