import { useMemo, useState } from "react";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { familiesFromRuntimeCatalog, type AIPromptRunValue } from "@flanksource/clicky-ui/ai";
import { RouterProvider, useBrowserRouter, useOperations } from "@flanksource/clicky-ui/rpc";
import { apiClient } from "../api";
import { useSessionCacheChanges } from "../hooks/useSessionCacheChanges";
import { isPromptBatchHandle, type PromptExecutionHandle } from "../hooks/usePromptRunStream";
import { AGENT_TOOLS } from "../promptAgentTools";
import {
  fetchPromptList,
  requiredOperation,
  resolvePromptOps,
  type PromptDetail,
  type PromptPreviewResult,
} from "../promptData";
import { SCRATCH_PROMPT, SCRATCH_PROMPT_ID } from "../promptDetailState";
import { resolveProvider } from "../promptWorkbenchHelpers";
import {
  CAPTAIN_SECRET_SELECTOR,
  errorMessage,
  fetchPermissionCatalog,
  fetchPromptDetail,
  fetchPromptSchema,
  promptActionParams,
  submitPromptOperation,
} from "../promptWorkbenchApi";
import { usePromptRuntimeProfiles } from "../runtimeProfilesData";
import { useWhoamiCatalog } from "../whoamiCatalog";
import { RunLive } from "./RunLive";
import { RunSetup } from "./RunSetup";
import { fetchRunSeed, runBody, runIdsFromPath, runPath, startingValue, withAvailableModes, type RunSeed } from "./runApi";

type Navigate = (to: string) => void;

/** `/run`: set up one prompt run, then watch it at `/run/<runId>`. */
export function RunPage() {
  const client = useMemo(
    () => new QueryClient({ defaultOptions: { queries: { retry: false, refetchOnWindowFocus: false } } }),
    [],
  );
  return (
    <QueryClientProvider client={client}>
      <RunRoutes />
    </QueryClientProvider>
  );
}

function RunRoutes() {
  useSessionCacheChanges();
  const router = useBrowserRouter();
  const seed = useQuery({ queryKey: ["run-seed"], queryFn: fetchRunSeed, staleTime: Infinity });
  const runIds = runIdsFromPath(router.pathname);
  // A new run starts from the checkout as it is now, not as it was.
  const newRun = () => {
    void seed.refetch();
    router.navigate("/run");
  };
  return (
    <RouterProvider adapter={router}>
      {!seed.data ? (
        <Status error={seed.error} loading="Loading…" />
      ) : runIds.length > 0 ? (
        <RunLive key={runIds.join()} runIds={runIds} seed={seed.data} onNewRun={newRun} />
      ) : (
        <LoadedPrompt seed={seed.data} onNavigate={router.navigate} />
      )}
    </RouterProvider>
  );
}

function Status({ error, loading }: { error: unknown; loading: string }) {
  if (error) return <p role="alert" className="p-density-6 text-sm text-destructive">{errorMessage(error)}</p>;
  return <p className="p-density-6 text-sm text-muted-foreground">{loading}</p>;
}

function LoadedPrompt({ seed, onNavigate }: { seed: RunSeed; onNavigate: Navigate }) {
  const [promptId, setPromptId] = useState(seed.prompt ?? SCRATCH_PROMPT_ID);
  const [previous, setPrevious] = useState<AIPromptRunValue>();
  const { operations, error: operationsError } = useOperations(apiClient);
  const ops = useMemo(() => resolvePromptOps(operations), [operations]);
  const scratch = promptId === SCRATCH_PROMPT_ID;
  const detail = useQuery({
    queryKey: ["prompt", promptId],
    queryFn: () => fetchPromptDetail(requiredOperation(ops.get, "get"), promptId),
    enabled: !scratch && Boolean(ops.get),
  });
  // The runtime picker cannot show the prompt's mode before the catalog lists it.
  const catalog = useWhoamiCatalog();
  const prompt = scratch ? SCRATCH_PROMPT : detail.data;
  if (!prompt || !catalog.data) {
    return <Status error={operationsError ?? detail.error ?? catalog.error} loading="Loading prompt…" />;
  }
  const start = withAvailableModes(startingValue(prompt, seed, previous), catalog.data.runtimes);
  if (!start) {
    return <Status error="No model can run here yet. Run `captain whoami` to see what is missing." loading="" />;
  }
  return (
    <Setup
      key={prompt.id}
      seed={seed}
      ops={ops}
      prompt={prompt}
      start={start}
      onNavigate={onNavigate}
      onSelectPrompt={(id, value) => {
        setPrevious(value);
        setPromptId(id);
      }}
    />
  );
}

function Setup({
  seed,
  ops,
  prompt,
  start,
  onSelectPrompt,
  onNavigate,
}: {
  seed: RunSeed;
  ops: ReturnType<typeof resolvePromptOps>;
  prompt: PromptDetail;
  start: { value: AIPromptRunValue; notices: string[] };
  onSelectPrompt: (id: string, value: AIPromptRunValue) => void;
  onNavigate: Navigate;
}) {
  const [value, setValue] = useState(start.value);
  const [preview, setPreview] = useState<string>();
  const [error, setError] = useState(prompt.parseError);
  const [busy, setBusy] = useState<"preview" | "run">();
  const prompts = useQuery({
    queryKey: ["prompts"],
    queryFn: () => fetchPromptList(requiredOperation(ops.list, "list"), { source: "all", query: "" }),
    enabled: Boolean(ops.list),
  });
  const editor = useEditorCatalogs(value, prompt);

  async function act(kind: "preview" | "run", action: () => Promise<void>) {
    setBusy(kind);
    setError(undefined);
    try {
      await action();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(undefined);
    }
  }

  const submit = <T,>(op: typeof ops.run, name: string) =>
    submitPromptOperation<T>(requiredOperation(op, name), promptActionParams(prompt), runBody(value, prompt));

  return (
    <RunSetup
      place={seed.place}
      branches={seed.branches}
      notices={start.notices}
      prompts={prompts.data ?? []}
      prompt={prompt}
      onSelectPrompt={(id) => onSelectPrompt(id, value)}
      value={value}
      onChange={(next) => {
        setValue(next);
        setPreview(undefined);
      }}
      editor={editor.props}
      {...(preview === undefined ? {} : { preview })}
      {...(error ?? editor.error ? { error: error ?? errorMessage(editor.error) } : {})}
      previewing={busy === "preview"}
      starting={busy === "run"}
      onPreview={() =>
        void act("preview", async () => {
          const result = await submit<PromptPreviewResult>(ops.preview, "render");
          if (result.validationError) throw new Error(result.validationError);
          setPreview(result.user ?? "");
        })
      }
      onRun={() =>
        void act("run", async () => {
          const handle = await submit<PromptExecutionHandle>(ops.run, "run");
          const ids = isPromptBatchHandle(handle)
            ? handle.runs.map((run) => run.runId)
            : "runId" in handle
              ? [handle.runId]
              : [];
          if (ids.length > 0) return onNavigate(runPath(ids));
          throw new Error(
            ("skipReason" in handle && handle.skipReason) || "The prompt completed without starting a session.",
          );
        })
      }
    />
  );
}

/** The catalogs the run editor picks models, tools, presets and sandboxes from. */
function useEditorCatalogs(value: AIPromptRunValue, prompt: PromptDetail) {
  const whoami = useWhoamiCatalog();
  const schema = useQuery({ queryKey: ["prompt-schema"], queryFn: fetchPromptSchema });
  const profiles = usePromptRuntimeProfiles();
  const models = whoami.data?.models ?? [];
  const mode = value.spec?.mode ?? prompt.mode;
  const provider = resolveProvider(models, value.spec?.model ?? prompt.model);
  const permissions = useQuery({
    queryKey: ["permission-catalog", provider, mode],
    queryFn: () => fetchPermissionCatalog({ provider: provider!, mode: mode! }),
    enabled: Boolean(provider && mode),
  });
  const cliArgs = schema.data?.runtimeAdapters?.find(
    (adapter) => adapter.provider === provider && adapter.mode === mode,
  )?.args;
  return {
    error: whoami.error ?? schema.error ?? profiles.error ?? permissions.error,
    props: {
      models,
      families: familiesFromRuntimeCatalog(whoami.data?.runtimes),
      tools: AGENT_TOOLS,
      secretSelector: CAPTAIN_SECRET_SELECTOR,
      ...profiles.editorProps,
      ...(permissions.data ? { permissionCatalog: permissions.data } : {}),
      ...(cliArgs ? { cliOptions: { schema: cliArgs } } : {}),
      ...(schema.data?.sandboxes ? { sandboxCatalog: schema.data.sandboxes } : {}),
    },
  };
}
