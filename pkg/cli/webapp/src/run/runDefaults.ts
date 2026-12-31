import { keepPreviousData, useQuery } from "@tanstack/react-query";
import type { AIPromptRunValue, ResolvedRuntimeSpec, RuntimeCatalogFamily } from "@flanksource/clicky-ui/ai";
import type { ChatModel } from "@flanksource/clicky-ui/chat";
import type { PromptDetail } from "../promptData";
import { isScratchPrompt } from "../promptDetailState";
import { resolveProvider } from "../promptWorkbenchHelpers";
import { unavailableMode, withAvailableModes } from "./runApi";

/** What the server would use for everything the page leaves unset. */
export type RunDefaults = {
  resolution: ResolvedRuntimeSpec;
  /** Nothing names a model, and the run needs one. */
  missingModel?: boolean;
  /** The prompt only runs its checks, so no agent has to be available. */
  verifyOnly?: boolean;
  /** Why the agent could not ask questions here. */
  cannotAsk?: string;
};

export const NO_MODEL = "No model configured. Run `captain configure`, or choose one above.";

/** The choices the rest of the runtime follows from: effort and mode are saved per provider. */
function choices({ presets, spec = {} }: AIPromptRunValue) {
  const { model, mode, effort, permissions } = spec;
  return {
    ...(presets ? { presets } : {}),
    spec: {
      ...(model ? { model } : {}),
      ...(mode ? { mode } : {}),
      ...(effort ? { effort } : {}),
      ...(permissions ? { permissions } : {}),
    },
  };
}

/** The configured values beneath `value`, reread whenever a choice they depend on changes. */
export function useRunDefaults(prompt: PromptDetail | undefined, value: AIPromptRunValue) {
  const id = !prompt || isScratchPrompt(prompt) ? "" : prompt.id;
  const body = JSON.stringify(choices(value));
  return useQuery({
    queryKey: ["run-defaults", id, body],
    queryFn: () => fetchRunDefaults(id, body),
    enabled: Boolean(prompt),
    placeholderData: keepPreviousData,
  });
}

async function fetchRunDefaults(id: string, body: string): Promise<RunDefaults> {
  const response = await fetch(`/api/captain/prompt/ui/defaults?${new URLSearchParams({ prompt: id })}`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body,
  });
  if (!response.ok) throw new Error((await response.text()).trim() || `Defaults failed with ${response.status}`);
  return (await response.json()) as RunDefaults;
}

/** `withAvailableModes`, also for a configured mode: it is copied into the request only when it has to change. */
export function withAvailableDefaults(value: AIPromptRunValue, defaults: RunDefaults, catalog: Catalog) {
  const compared = Boolean(value.runtimes?.length);
  const { model, mode } = defaults.resolution.spec;
  const asked = value.spec?.mode ?? mode;
  const effective = compared ? value : { ...value, spec: { ...value.spec, model: value.spec?.model ?? model, mode: asked } };
  const available = withAvailableModes(effective, catalog.runtimes, (name) => resolveProvider(catalog.models, name));
  if (!available || compared) return available;
  const next = available.value.spec?.mode;
  return { notices: available.notices, value: next === asked ? value : { ...value, spec: { ...value.spec, mode: next } } };
}

type Catalog = { models: ChatModel[]; runtimes: RuntimeCatalogFamily[] };

/**
 * The catalog the editor shows for what `value` really runs on, and why that
 * cannot run here. The runtime picker drops a mode or model it cannot offer, and
 * fails on a mode nobody offers, so the ones in use are shown as available.
 */
export function shownCatalog(
  value: AIPromptRunValue,
  defaults: RunDefaults | undefined,
  catalog: Catalog,
): { catalog: Catalog; unavailable?: string } {
  const inherited = defaults?.resolution.spec;
  const single = { model: value.spec?.model ?? inherited?.model, mode: value.spec?.mode ?? inherited?.mode };
  const used = (value.runtimes?.length ? value.runtimes : [single]).map(({ model, mode }) => {
    const provider = resolveProvider(catalog.models, model);
    return { model, mode, provider, why: unavailableMode(mode, catalog.runtimes, provider) };
  });
  const stuck = used.filter((runtime) => runtime.why);
  if (stuck.length === 0) return { catalog };
  const availability = { state: "available" as const };
  return {
    ...(defaults?.verifyOnly ? {} : { unavailable: [...new Set(stuck.map((runtime) => runtime.why!))].join(" ") }),
    catalog: {
      runtimes: catalog.runtimes.map((family) => ({
        ...family,
        modes: family.modes.map((entry) =>
          stuck.some(({ mode, provider }) => mode === entry.mode && (!provider || provider === family.provider))
            ? { ...entry, disabled: false, availability }
            : entry,
        ),
      })),
      models: catalog.models.map((entry) =>
        stuck.some(({ model, mode }) => (entry.runtime?.model ?? entry.id) === model && (entry.runtime?.mode ?? mode) === mode)
          ? { ...entry, configured: true, availability }
          : entry,
      ),
    },
  };
}
