import { useEffect, useMemo, useState } from "react";
import {
  type InfiniteData,
  keepPreviousData,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  CommandPalette as Palette,
  type CommandGroup,
} from "@flanksource/clicky-ui/components";
import { UiCode2, UiSearch, UiTerminal } from "@flanksource/clicky-ui/icons";
import { useOperations } from "@flanksource/clicky-ui/rpc";
import { apiClient } from "./api";
import {
  fetchResidentSessions,
  fetchSessionSearch,
  projectLabel,
  sessionTitle,
  shortID,
  type SessionListResult,
  type SessionRecord,
} from "./sessionData";
import { fetchPromptList, resolvePromptOps } from "./promptData";
import { directSessionId } from "./commandPaletteHelpers";
import { WHOAMI_CATALOG_QUERY_KEY } from "./whoamiCatalog";
import type { WhoamiResult } from "./WhoamiModel";

const GROUP_CAP = 8;
const DEBOUNCE_MS = 200;

function sessionKeywords(row: SessionRecord) {
  return [
    row.key,
    row.id,
    row.project,
    row.source,
    row.model,
    row.gitBranch,
    row.slug,
  ].filter((value): value is string => !!value);
}

export function CommandPalette({
  open,
  onOpenChange,
  onNavigate,
}: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onNavigate: (to: string) => void;
}) {
  const client = useQueryClient();
  const [query, setQuery] = useState("");
  const term = query.trim();
  const [debounced, setDebounced] = useState("");
  useEffect(() => {
    if (!open || !term) {
      if (!open) setQuery("");
      setDebounced("");
      return;
    }
    const timer = setTimeout(() => setDebounced(term), DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [open, term]);
  const { operations } = useOperations(apiClient);
  const { list } = useMemo(() => resolvePromptOps(operations), [operations]);
  const promptsQuery = useQuery({
    queryKey: ["prompts", list?.path, list?.method, "all", ""],
    queryFn: () => fetchPromptList(list!, { source: "all", query: "" }),
    enabled: open && Boolean(list),
    staleTime: 60_000,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });
  const resident = useQuery({
    queryKey: ["palette-sessions", { resident: true }],
    queryFn: async () => ({ sessions: await fetchResidentSessions() }),
    enabled: open,
    subscribed: open,
    staleTime: "static",
    gcTime: 0,
  });
  const recent = open
    ? [
        ...client
          .getQueriesData<SessionListResult>({
            queryKey: ["sessions-dashboard"],
          })
          .flatMap(([, page]) => page?.sessions ?? []),
        ...client
          .getQueriesData<InfiniteData<SessionListResult>>({
            queryKey: ["sessions"],
          })
          .flatMap(
            ([, data]) => data?.pages.flatMap((page) => page.sessions) ?? [],
          ),
        ...(resident.data?.sessions ?? []),
      ]
    : [];
  const local = new Map(recent.map((row) => [row.key, row]));
  const needle = term.toLowerCase();
  const matches = (value: string) => value.toLowerCase().includes(needle);
  const localCount = Array.from(local.values()).filter(
    (row) => matches(sessionTitle(row)) || sessionKeywords(row).some(matches),
  ).length;
  const needsHistory = open && !!term && localCount < GROUP_CAP;
  const enabled = needsHistory && term === debounced && !resident.isFetching;
  const history = useQuery({
    queryKey: ["palette-sessions", debounced],
    queryFn: () => fetchSessionSearch({ query: debounced, limit: 20 }),
    staleTime: "static",
    placeholderData: keepPreviousData,
    enabled,
  });
  const page = enabled ? history.data : undefined;
  // History also matches fields omitted from compact picker rows.
  const historyIds = new Set(page?.sessions.map((row) => row.key));
  const searching =
    !!term &&
    (promptsQuery.isFetching ||
      (needsHistory && (!enabled || history.isFetching)));
  const direct = directSessionId(term);
  const groups: CommandGroup[] = [];
  if (direct)
    groups.push({
      id: "lookup",
      items: [
        {
          id: "id:" + direct,
          icon: UiSearch,
          label: "Open session by id",
          description: direct,
          onSelect: () => onNavigate("/sessions/" + encodeURIComponent(direct)),
        },
      ],
    });
  const seen = new Set<string>();
  for (const [id, heading, rows] of [
    [
      "active",
      "Active sessions",
      term ? [] : recent.filter((row) => row.live?.active),
    ],
    [
      "sessions",
      term ? "Sessions" : "Recent sessions",
      term ? [...local.values(), ...(page?.sessions ?? [])] : recent,
    ],
  ] as const) {
    groups.push({
      id,
      heading,
      limit: GROUP_CAP,
      items: rows.flatMap((row) => {
        if (seen.has(row.key)) return [];
        seen.add(row.key);
        return [
          {
            id: "session:" + row.key,
            icon: UiTerminal,
            label: sessionTitle(row),
            keywords: historyIds.has(row.key) ? [term] : sessionKeywords(row),
            description: shortID(row.id) || row.key,
            trailing: row.project ? projectLabel(row.project) : row.source,
            onSelect: () =>
              onNavigate("/sessions/" + encodeURIComponent(row.key)),
          },
        ];
      }),
    });
  }
  const docs = open ? (promptsQuery.data ?? []) : [];
  const promptGroup: CommandGroup = {
    id: "prompts",
    heading: "Prompts",
    limit: GROUP_CAP,
    items: Array.from(new Map(docs.map((p) => [p.id, p])).values(), (p) => ({
      id: "prompt:" + p.id,
      icon: UiCode2,
      label: p.name,
      keywords: [p.description, p.source, p.path, p.model, p.mode].filter(
        (v): v is string => !!v,
      ),
      description: p.relPath || p.path,
      trailing: p.sourceKind,
      onSelect: () => onNavigate("/prompts/" + encodeURIComponent(p.id)),
    })),
  };
  groups.push(promptGroup);
  const catalog = client.getQueryData<WhoamiResult>(WHOAMI_CATALOG_QUERY_KEY);
  groups.push({
    id: "models",
    heading: "Models",
    limit: GROUP_CAP,
    items: Array.from(
      new Map(catalog?.models?.map((m) => [m.id, m])).values(),
    ).map((m) => ({
      id: "model:" + m.id,
      label: m.id,
      onSelect: () => onNavigate("/whoami"),
    })),
  });
  groups.push({
    id: "navigation",
    heading: "Navigation",
    items: [
      ["Sessions", "/sessions"],
      ["Prompts", "/prompts"],
      ["Providers and models", "/whoami"],
    ].map(([label, path]) => ({
      id: path,
      label,
      onSelect: () => onNavigate(path),
    })),
  });
  const promptCount = promptGroup.items.filter(
    (item) =>
      matches(item.label) ||
      matches(item.description ?? "") ||
      item.keywords?.some(matches),
  ).length;
  const more =
    Math.max(0, (page?.total ?? localCount) - GROUP_CAP) +
    Math.max(0, promptCount - GROUP_CAP);
  const error =
    (enabled ? history.error : null) ?? promptsQuery.error ?? resident.error;
  return (
    <Palette
      open={open}
      onOpenChange={onOpenChange}
      groups={groups}
      query={query}
      onQueryChange={setQuery}
      ariaLabel="Search sessions and prompts"
      placeholder="Search sessions, prompts, or paste a session id…"
      footer={
        error?.message ??
        (searching
          ? "Searching…"
          : !term
            ? "Type to search sessions and prompts"
            : more
              ? "+" + more + " more"
              : undefined)
      }
      emptyState={searching ? "Searching…" : "No sessions or prompts match"}
    />
  );
}
