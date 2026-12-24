import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { fetchSession } from "../sessionData";
import { useSessionHistory } from "./useSessionHistory";

vi.mock("../sessionData", () => ({ fetchSession: vi.fn() }));

it("keeps the transcript mounted while fetching older messages and stops at the first message", async () => {
  const id = "session-1";
  const messages = Array.from({ length: 115 }, (_, index) => ({
    id: String(index), role: "assistant" as const, parts: [],
  }));
  const session = {
    captainId: id,
    detailAvailable: true,
    summary: { key: id, id, source: "claude", messages: messages.length, toolCalls: 0 },
  };
  const detail = { id, source: "claude", messages };
  const page = {
    ...detail,
    messages: messages.slice(-100),
    window: { messages: messages.length, events: 0, toolCalls: 0 },
  };
  vi.mocked(fetchSession).mockResolvedValueOnce({ total: 1, sessions: [{ ...session, detail: page }] });
  const client = new QueryClient();
  const { result } = renderHook(() => useSessionHistory(id), {
    wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
  });
  await waitFor(() => expect(result.current.history.onReachStart).toBeDefined());
  vi.mocked(fetchSession).mockResolvedValue({ total: 1, sessions: [{ ...session, detail }] });
  act(() => result.current.history.onReachStart?.());
  expect(result.current.query.data?.sessions[0]?.detail).toEqual(page);
  await waitFor(() => expect(result.current.query.data?.sessions[0]?.detail).toEqual(detail));
  expect(fetchSession).toHaveBeenLastCalledWith(id, { tail: 200 });
  expect(result.current.history.onReachStart).toBeUndefined();
});
