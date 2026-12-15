import { useEffect, useMemo, useState } from "react";
import {
  type InfiniteData,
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
  fetchSessionSearch,
  projectLabel,
  sessionTitle,
  shortID,
  type SessionListResult,
} from "./sessionData";
import {
  fetchPromptList,
  resolvePromptOps,
  type PromptSummary,
} from "./promptData";
import { directSessionId } from "./commandPaletteHelpers";
import { WHOAMI_CATALOG_QUERY_KEY } from "./whoamiCatalog";
import type { WhoamiResult } from "./WhoamiModel";

const GROUP_CAP = 8;
const DEBOUNCE_MS = 200;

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
  const [debounced, setDebounced] = useState("");
  useEffect(() => {
    if (!open) {
      setQuery("");
      setDebounced("");
      return;
    }
    const timer = setTimeout(() => setDebounced(query.trim()), DEBOUNCE_MS);
    return () => clearTimeout(timer);
  }, [open, query]);
  const term = query.trim();
  const enabled = open && !!term && term === debounced;
  const sessionsQuery = useQuery({
    queryKey: ["palette-sessions", debounced],
    queryFn: () => fetchSessionSearch({ query: debounced, limit: 20 }),
    enabled,
  });

  const { operations } = useOperations(apiClient);
  const promptOps = useMemo(() => resolvePromptOps(operations), [operations]);
  const promptsQuery = useQuery({
    queryKey: ["palette-prompts", promptOps.list?.path, debounced],
    queryFn: () =>
      fetchPromptList(promptOps.list!, { source: "all", query: debounced }),
    enabled: enabled && Boolean(promptOps.list),
  });

  const sessions = enabled ? (sessionsQuery.data?.sessions ?? []) : [];
  const prompts = enabled ? (promptsQuery.data ?? []) : [];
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
  const recent =
    open && !term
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
        ]
      : [];
  const seen = new Set<string>();
  for (const [id, heading, rows] of [
    ["active", "Active sessions", recent.filter((row) => row.live?.active)],
    [
      "sessions",
      term ? "Sessions" : "Recent sessions",
      term ? sessions : recent,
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
            description: shortID(row.id) || row.key,
            trailing: row.project ? projectLabel(row.project) : row.source,
            onSelect: () =>
              onNavigate("/sessions/" + encodeURIComponent(row.key)),
          },
        ];
      }),
    });
  }
  const docs = term
    ? prompts
    : ["prompts", "palette-prompts"]
        .flatMap((key) =>
          client.getQueriesData<PromptSummary[]>({ queryKey: [key] }),
        )
        .flatMap(([, items]) => items ?? []);
  groups.push({
    id: "prompts",
    heading: "Prompts",
    limit: GROUP_CAP,
    items: Array.from(new Map(docs.map((p) => [p.id, p])).values(), (p) => ({
      id: "prompt:" + p.id,
      icon: UiCode2,
      label: p.name,
      description: p.relPath || p.path,
      trailing: p.sourceKind,
      onSelect: () => onNavigate("/prompts/" + encodeURIComponent(p.id)),
    })),
  });
  const matches = (label: string) =>
    label.toLowerCase().includes(term.toLowerCase());
  const catalog = client.getQueryData<WhoamiResult>(WHOAMI_CATALOG_QUERY_KEY);
  groups.push({
    id: "models",
    heading: "Models",
    limit: GROUP_CAP,
    items: Array.from(new Map(catalog?.models?.map((m) => [m.id, m])).values())
      .filter((m) => matches(m.id))
      .map((m) => ({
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
    ]
      .filter(([label]) => matches(label))
      .map(([label, path]) => ({
        id: path,
        label,
        onSelect: () => onNavigate(path),
      })),
  });
  const more =
    Math.max(0, (sessionsQuery.data?.total ?? sessions.length) - GROUP_CAP) +
    Math.max(0, prompts.length - GROUP_CAP);
  return (
    <Palette
      open={open}
      onOpenChange={onOpenChange}
      groups={groups}
      filter={false}
      query={query}
      onQueryChange={setQuery}
      ariaLabel="Search sessions and prompts"
      placeholder="Search sessions, prompts, or paste a session id…"
      loading={
        !!term &&
        (!enabled || sessionsQuery.isFetching || promptsQuery.isFetching)
      }
      footer={
        !term
          ? "Type to search sessions and prompts"
          : enabled && more
            ? "+" + more + " more"
            : undefined
      }
      emptyState={
        sessionsQuery.error?.message ??
        promptsQuery.error?.message ??
        "No sessions or prompts match"
      }
    />
  );
}
