import type { ReactNode } from "react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook, waitFor } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AIPromptRunValue, ResolvedRuntimeSpec } from "@flanksource/clicky-ui/ai";
import { SCRATCH_PROMPT } from "../promptDetailState";
import { MODELS, PROMPT, RUNTIMES } from "./fixtures";
import { shownCatalog, useRunDefaults, withAvailableDefaults, type RunDefaults } from "./runDefaults";

const catalog = { models: MODELS, runtimes: RUNTIMES };
const configured = (spec: ResolvedRuntimeSpec["spec"]): RunDefaults => ({ resolution: { spec, constraints: {}, trace: [] } });

afterEach(() => vi.unstubAllGlobals());

describe("useRunDefaults", () => {
  it("asks for the prompt's defaults again only when a choice they depend on changes", async () => {
    const fetch = vi.fn(async (_url: string, _init: RequestInit) => Response.json(configured({ model: "gpt-6.2-sol", mode: "agent" })));
    vi.stubGlobal("fetch", fetch);
    const client = new QueryClient();
    const wrapper = ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
    const { result, rerender } = renderHook(({ value }) => useRunDefaults(PROMPT, value), {
      wrapper,
      initialProps: { value: { variables: { target: "a" }, spec: { prompt: { user: "text" } } } as AIPromptRunValue },
    });
    await waitFor(() => expect(result.current.data?.resolution.spec.model).toBe("gpt-6.2-sol"));
    expect(fetch.mock.calls[0]![0]).toBe("/api/captain/prompt/ui/defaults?prompt=review");
    expect(JSON.parse(String(fetch.mock.calls[0]![1].body))).toEqual({ spec: {} });

    rerender({ value: { variables: { target: "b" }, spec: { prompt: { user: "more" } } } });
    expect(fetch).toHaveBeenCalledOnce();

    rerender({ value: { presets: ["fast"], spec: { model: "claude-sonnet-5" } } });
    await waitFor(() => expect(fetch).toHaveBeenCalledTimes(2));
    expect(JSON.parse(String(fetch.mock.calls[1]![1].body))).toEqual({ presets: ["fast"], spec: { model: "claude-sonnet-5" } });
  });

  it("names no prompt for a one-off one, and reports why the server refused", async () => {
    const fetch = vi.fn(async (_url: string) => new Response("bad config\n", { status: 422 }));
    vi.stubGlobal("fetch", fetch);
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const { result } = renderHook(() => useRunDefaults(SCRATCH_PROMPT, {}), {
      wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
    });
    await waitFor(() => expect(result.current.error?.message).toBe("bad config"));
    expect(fetch.mock.calls[0]![0]).toBe("/api/captain/prompt/ui/defaults?prompt=");
  });
});

describe("withAvailableDefaults", () => {
  it("leaves a configured mode that can run here out of the request", () => {
    const value: AIPromptRunValue = { spec: {} };
    expect(withAvailableDefaults(value, configured({ mode: "agent" }), catalog)).toEqual({ value, notices: [] });
  });

  it("says what is missing when the configured model's provider cannot run, without borrowing another's mode", () => {
    const value: AIPromptRunValue = { spec: {} };
    const availability = { state: "not_authenticated" as const, reason: "Codex is not authenticated." };
    const codex = { family: "codex", provider: "openai", catalogPrefix: "openai", modes: [{ mode: "agent" as const, schema: {} as never, availability }] };
    const models = [...MODELS, { id: "gpt-6.2-sol", provider: "openai", label: "Sol", reasoning: true }];
    const start = withAvailableDefaults(value, configured({ model: "gpt-6.2-sol", mode: "agent" }), { models, runtimes: [...RUNTIMES, codex] });
    expect(start?.value).toEqual(value);
    expect(start?.notices).toEqual([]);

    const shown = shownCatalog(value, configured({ model: "gpt-6.2-sol", mode: "agent" }), { models, runtimes: [codex] });
    expect(shown.unavailable).toBe("This run asks for agent mode, which is not available here. Codex is not authenticated.");
    expect(shown.catalog.runtimes[0]!.modes[0]!.availability).toEqual({ state: "available" });
    expect(shown.catalog.models).toEqual([...MODELS, { ...models[MODELS.length], configured: true, availability: { state: "available" } }]);
    const verifyOnly = { ...configured({ model: "gpt-6.2-sol", mode: "agent" }), verifyOnly: true };
    expect(shownCatalog(value, verifyOnly, { models, runtimes: [codex] })).toEqual({ catalog: shown.catalog });
  });

  it("shows the catalog as it is while everything in use can run", () => {
    expect(shownCatalog({ runtimes: [{ model: "claude-opus-5-6", mode: "agent" }] }, configured({ mode: "cmux" }), catalog)).toEqual({ catalog });
  });

  it("replaces a configured mode that cannot, and says so", () => {
    const start = withAvailableDefaults({ spec: {} }, configured({ mode: "cmux" }), catalog);
    expect(start?.value.spec?.mode).toBe("agent");
    expect(start?.notices[0]).toMatch(/cmux mode, which is not available here/);
  });

  it("goes by the request's own mode when it names one", () => {
    const value: AIPromptRunValue = { spec: { mode: "cli" } };
    expect(withAvailableDefaults(value, configured({ mode: "cmux" }), catalog)).toEqual({ value, notices: [] });
  });
});
