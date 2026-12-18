import { useState } from "react";
import { keepPreviousData, useQuery } from "@tanstack/react-query";
import { fetchSession } from "../sessionData";

const pageSize = 100;

export type SessionHistoryProps = {
  onReachStart?: () => void;
  loadingOlder?: boolean;
};

export function useSessionHistory(id: string) {
  const [tail, setTail] = useState(pageSize);
  const query = useQuery({
    queryKey: ["session", id, tail],
    queryFn: () => fetchSession(id, { tail }),
    placeholderData: keepPreviousData,
    gcTime: 0,
  });
  const hasOlder = query.data?.sessions.some(({ detail }) =>
    (detail?.window?.messages ?? 0) > (detail?.messages?.length ?? 0),
  );
  const history: SessionHistoryProps = {
    loadingOlder: query.isPlaceholderData,
    ...(hasOlder && !query.isPlaceholderData
      ? { onReachStart: () => setTail(tail + pageSize) }
      : {}),
  };
  return { query, history };
}
