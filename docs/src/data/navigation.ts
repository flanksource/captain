export type DocItem = {
  label: string;
  href: string;
  description?: string;
  status?: "ready" | "stub";
};

export type DocSection = {
  label: string;
  items: DocItem[];
};

export const docSections: DocSection[] = [
  {
    label: "Start",
    items: [
      {
        label: "Overview",
        href: "/overview/",
        description: "Documentation map for Captain.",
        status: "ready",
      },
      {
        label: "Quick start",
        href: "/quickstart/",
        description: "Install the binary, check runtimes, run and verify a prompt.",
        status: "ready",
      },
    ],
  },
  {
    label: "Prompts",
    items: [
      {
        label: "Prompts Overview",
        href: "/prompts/",
        description: "Prompt engine responsibilities and data flow.",
        status: "ready",
      },
      {
        label: "Prompt CLI",
        href: "/prompts/cli/",
        description: "Commands, examples, help, color, and structured output.",
        status: "ready",
      },
      {
        label: "Prompt Format",
        href: "/prompts/format/",
        description: ".prompt frontmatter, roles, and variables.",
        status: "ready",
      },
      {
        label: "Runtime Overlay",
        href: "/prompts/runtime/",
        description: "Spec, model, permissions, memory, budget, and setup.",
        status: "ready",
      },
      {
        label: "Sources and API",
        href: "/prompts/sources-api/",
        description: "Prompt source discovery, render API, and run stream.",
        status: "ready",
      },
      {
        label: "Prompt Hooks",
        href: "/prompts/hooks/",
        description: "Prompts that decorate every saved plan revision or enrich a run's initial prompt.",
        status: "ready",
      },
    ],
  },
  {
    label: "Todos",
    items: [
      {
        label: "Todo Execution",
        href: "/todos/",
        description: "How gavel drives Captain's agent runtime to execute TODOs.",
        status: "ready",
      },
      {
        label: "Todo Format",
        href: "/todos/format/",
        description: "Providers, file schema, statuses, and creation paths.",
        status: "ready",
      },
      {
        label: "Execution and Verification",
        href: "/todos/execution/",
        description: "Run modes, drivers, check loop, plan review, and AI verify.",
        status: "ready",
      },
    ],
  },
  {
    label: "AI Agents",
    items: [
      {
        label: "AI Agents Overview",
        href: "/agents/",
        description: "The generate→verify loop, its hooks, and how a host embeds it.",
        status: "ready",
      },
      {
        label: "Verification",
        href: "/agents/verification/",
        description: "Verifier kinds, workflow.verify, the fixture-runner contract, and captain verify.",
        status: "ready",
      },
      {
        label: "Embedding a Run",
        href: "/agents/embedding/",
        description: "pkg/promptrun.Run — Input, hooks, timeouts, verify-only runs, and Result.",
        status: "ready",
      },
      {
        label: "Approvals",
        href: "/agents/approvals/",
        description: "The durable tool-approval broker (pkg/ai/approval.Broker).",
        status: "ready",
      },
      {
        label: "Runs on Agent Substrate",
        href: "/agents/substrate/",
        description: "The substrate sandbox: a whole run in an agent-substrate environment of its own.",
        status: "ready",
      },
    ],
  },
  {
    label: "Reference",
    items: [
      {
        label: "Serve",
        href: "/serve/",
        description: "Embedded API and web UI.",
        status: "ready",
      },
      {
        label: "Sessions",
        href: "/sessions/",
        description: "Claude and Codex history surfaces.",
        status: "ready",
      },
      {
        label: "Configuration",
        href: "/configuration/",
        description: "Saved defaults and runtime toggles.",
        status: "ready",
      },
      {
        label: "Fixtures",
        href: "/fixtures/",
        description: "Benchmark fixtures and evidence reports.",
        status: "ready",
      },
      {
        label: "Sandboxes",
        href: "/sandboxes/",
        description: "Isolation, container images, git-agent workers and credentials.",
        status: "ready",
      },
    ],
  },
];

export function isActivePath(currentPath: string, href: string) {
  const normalizedCurrent = normalizePath(currentPath);
  const normalizedHref = normalizePath(href);
  return normalizedCurrent === normalizedHref;
}

function normalizePath(path: string) {
  if (path === "") return "/";
  if (path === "/") return "/";
  return path.endsWith("/") ? path : `${path}/`;
}

