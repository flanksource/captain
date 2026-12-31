import { afterEach, describe, expect, it, vi } from "vitest";
import type { RuntimeCatalogFamily } from "@flanksource/clicky-ui/ai";
import type { PromptDetail } from "../promptData";
import { SCRATCH_PROMPT } from "../promptDetailState";
import { PLACE, PLACE_WITHOUT_GIT, PROMPT } from "./fixtures";
import { elapsedLabel, runBody, runIdsFromPath, runPath, runPhase, runWorkspace, startingValue, unavailableMode, withAvailableModes, answerApproval, pendingTools, runTranscript, type RunSeed } from "./runApi";
import { withNewWorktree, withoutWorktree, worktreeChoice } from "./worktree";

const SEED: RunSeed = { place: { ...PLACE, dirty: 0 }, branches: [], exitMode: "result" };
const DECLARES_WORKTREE: PromptDetail = {
  ...PROMPT,
  run: { ...PROMPT.run, spec: withNewWorktree({}, "/repo", { base: "release", prefix: "bot", carryUncommitted: false }) },
};

describe("startingValue", () => {
  it("fills in what the command line named", () => {
    const value = startingValue(PROMPT, { ...SEED, variables: { target: "pkg/api" }, spec: { model: "opus" }, presets: ["fast"] });
    expect(value).toMatchObject({ variables: { target: "pkg/api" }, spec: { model: "opus" }, presets: ["fast"] });
    expect(worktreeChoice(value.spec)).toBeUndefined();
  });

  it("defaults to a new worktree beside uncommitted changes, without copying them", () => {
    const value = startingValue(SCRATCH_PROMPT, { ...SEED, place: { ...PLACE, dirty: 3 } });
    expect(worktreeChoice(value.spec)).toEqual({ base: "", prefix: "captain", carryUncommitted: false });
  });

  it("keeps the checkout outside git, and for a resumed session", () => {
    expect(worktreeChoice(startingValue(PROMPT, { ...SEED, place: { ...PLACE_WITHOUT_GIT, dirty: 3 } }).spec)).toBeUndefined();
    const resumed = { ...SEED, place: { ...PLACE, dirty: 3 }, spec: { sessionId: "s1" } };
    expect(worktreeChoice(startingValue(PROMPT, resumed).spec)).toBeUndefined();
  });

  it("shows the worktree a prompt declares", () => {
    expect(worktreeChoice(startingValue(DECLARES_WORKTREE, SEED).spec)).toMatchObject({ base: "release", prefix: "bot" });
  });

  it("starts from the prompt's own runtime, which the command line overrides", () => {
    const prompt: PromptDetail = { ...PROMPT, run: { ...PROMPT.run, spec: { model: "claude-sonnet-5", mode: "agent" } } };
    expect(startingValue(prompt, SEED).spec).toEqual({ model: "claude-sonnet-5", mode: "agent" });
    expect(startingValue(prompt, { ...SEED, spec: { model: "opus" } }).spec).toEqual({ model: "opus", mode: "agent" });
  });

  it("keeps only the place when the prompt is switched", () => {
    const setup = withNewWorktree({}, "/repo", { base: "main", prefix: "x", carryUncommitted: true }).setup;
    const value = startingValue(PROMPT, { ...SEED, variables: { target: "seeded" }, spec: { prompt: { user: "seeded" } } }, {
      variables: { other: 1 },
      spec: { model: "opus", prompt: { user: "text" }, setup },
    });
    expect(value.spec?.setup).toEqual(setup);
    expect(value.spec?.prompt?.user).toBeUndefined();
    expect(value.spec?.model).toBe(PROMPT.run.spec?.model);
    expect(value.variables).not.toHaveProperty("other");
    expect(value.variables).not.toMatchObject({ target: "seeded" });
  });
});

describe("runBody", () => {
  it("overrides a declared worktree only when the checkout was chosen", () => {
    const declared = startingValue(DECLARES_WORKTREE, SEED);
    expect(runBody(declared, DECLARES_WORKTREE)).toEqual(declared);
    expect(runBody({ ...declared, spec: withoutWorktree(declared.spec) }, DECLARES_WORKTREE)).toMatchObject({
      spec: { setup: { checkout: { worktree: { mode: "none" } } } },
    });
    expect(runBody({ spec: {} }, PROMPT)).toEqual({ spec: {} });
  });
});

describe("runPhase", () => {
  const live = { status: "streaming" as const, messages: [{ id: "1", role: "assistant" as const, parts: [] }] };
  const capabilities = { interrupt: true, steer: true, followUp: true, resume: true, setPermissionMode: true };
  it("reads the stream, its chat, and whether the command is still there", () => {
    expect(runPhase({ status: "connecting", messages: [] }, false)).toBe("starting");
    expect(runPhase(live, false)).toBe("running");
    expect(runPhase({ ...live, chatState: { runId: "r", status: "idle", turn: 1, capabilities } }, false)).toBe("idle");
    expect(runPhase(live, true)).toBe("disconnected");
    expect(runPhase({ ...live, status: "done" }, true)).toBe("finished");
    expect(runPhase({ ...live, status: "error", summary: { error: "stopped" } }, false)).toBe("stopped");
    expect(runPhase({ ...live, status: "error", summary: { error: "boom" } }, false)).toBe("failed");
  });
});

it("round-trips run ids through the page's path", () => {
  expect(runIdsFromPath(runPath(["a", "b/c"]))).toEqual(["a", "b/c"]);
  expect(runIdsFromPath("/run")).toEqual([]);
});

it("describes where a run works", () => {
  expect(runWorkspace(undefined, PLACE)).toEqual({ directory: PLACE.directory });
  expect(runWorkspace({ directory: "/w", branch: "b", base: "abc", baseBranch: "main" }, PLACE)).toEqual({
    directory: "/w", branch: "b", base: { sha: "abc", branch: "main" },
  });
});

it("labels elapsed time", () => {
  expect([4_000, 72_000, 3_720_000].map(elapsedLabel)).toEqual(["4s", "1m 12s", "1h 2m"]);
});

describe("withAvailableModes", () => {
  const missing = { state: "missing_executable" as const, reason: "`tsx` was not found on PATH.", remediation: "Install it." };
  const schema = {} as RuntimeCatalogFamily["modes"][number]["schema"];
  const catalog: RuntimeCatalogFamily[] = [
    { family: "claude", provider: "anthropic", catalogPrefix: "anthropic", modes: [{ mode: "api", schema }, { mode: "agent", schema, availability: missing }, { mode: "cli", schema }] },
    { family: "codex", provider: "openai", catalogPrefix: "openai", modes: [{ mode: "api", schema }] },
  ];
  it("swaps a mode that cannot run here and says why", () => {
    const result = withAvailableModes({ spec: { model: "m", mode: "agent" }, runtimes: [{ mode: "api" }, { mode: "agent" }] }, catalog);
    expect(result?.value).toEqual({ spec: { model: "m", mode: "cli" }, runtimes: [{ mode: "api" }, { mode: "cli" }] });
    expect(result?.notices).toEqual([
      "This run asks for agent mode, which is not available here. `tsx` was not found on PATH. Install it. Using cli mode instead.",
    ]);
  });
  it("goes by the provider of the run's own model", () => {
    const login = { state: "not_authenticated" as const, reason: "Codex Agent is not authenticated.", remediation: "Run `codex login`." };
    const mixed: RuntimeCatalogFamily[] = [
      { ...catalog[0]!, modes: [{ mode: "agent", schema }] },
      { ...catalog[1]!, modes: [{ mode: "agent", schema, availability: login }, { mode: "cli", schema }] },
    ];
    const provider = () => "openai";
    expect(withAvailableModes({ spec: { model: "sol", mode: "agent" } }, mixed, provider)).toEqual({
      value: { spec: { model: "sol", mode: "cli" } },
      notices: ["This run asks for agent mode, which is not available here. Codex Agent is not authenticated. Run `codex login`. Using cli mode instead."],
    });
    const loggedOut = [mixed[0]!, { ...mixed[1]!, modes: [mixed[1]!.modes[0]!] }];
    expect(withAvailableModes({ spec: { model: "sol", mode: "agent" } }, loggedOut, provider)).toEqual({
      value: { spec: { model: "sol", mode: "agent" } },
      notices: [],
    });
    expect(unavailableMode("agent", loggedOut, "openai")).toBe(
      "This run asks for agent mode, which is not available here. Codex Agent is not authenticated. Run `codex login`.",
    );
    expect(unavailableMode("agent", loggedOut, "anthropic")).toBeUndefined();
  });
  it("leaves runnable and unset modes alone, and reports when nothing can run", () => {
    expect(withAvailableModes({ spec: { mode: "api" } }, catalog)).toEqual({ value: { spec: { mode: "api" } }, notices: [] });
    expect(withAvailableModes({ spec: {} }, catalog)?.notices).toEqual([]);
    expect(withAvailableModes({ spec: {} }, [{ ...catalog[0]!, modes: [catalog[0]!.modes[1]!] }])).toBeUndefined();
  });
});

describe("runTranscript", () => {
  const text = (id: string, role: string, value: string) => ({ id, role, parts: [{ type: "text", text: value }] });
  const tool = (id: string) => ({ id, role: "assistant", parts: [{ type: "dynamic-tool", toolCallId: "toolu_1" }] });
  const prompt = text("s1", "user", "Review it");

  it("shows each message once, though the saved copy has other ids", () => {
    const live = [tool("toolu_1"), text("run:2", "assistant", "Fixed it.")];
    expect(runTranscript([prompt, tool("s2"), text("s3", "assistant", "Fixed it.")], live)).toEqual([prompt, ...live]);
    const streaming = [text("run:1", "assistant", "I'll st")];
    expect(runTranscript([prompt, text("s2", "assistant", "I'll start here")], streaming)).toEqual([prompt, ...streaming]);
  });

  it("starts with the run's prompt until the saved session has it", () => {
    const opening = text("run-prompt", "user", "Review it");
    const live = [tool("toolu_1")];
    expect(runTranscript([], live, "Review it")).toEqual([opening, ...live]);
    expect(runTranscript([], [], "Review it")).toEqual([opening]);
    expect(runTranscript([prompt, tool("s2")], live, "Review it")).toEqual([prompt, ...live]);
    const earlier = [text("s0", "user", "Before"), text("s1", "assistant", "Done")];
    expect(runTranscript(earlier, live, "Review it")).toEqual([...earlier, opening, ...live]);
  });

  it("keeps a dated saved prompt ahead of undated live messages once sorted by time", () => {
    const dated = { ...prompt, provenance: { timestamp: "2026-12-22T09:22:41Z", source: "claude" } };
    const messages = runTranscript([dated], [tool("toolu_1")], "Review it");
    const sorted = [...messages].sort((a, b) =>
      (a.provenance?.timestamp || "").localeCompare(b.provenance?.timestamp || ""),
    );
    expect(sorted).toEqual([{ ...prompt, provenance: { source: "claude" } }, tool("toolu_1")]);
  });

  it("keeps what the session held before the run", () => {
    const earlier = text("s0", "assistant", "An earlier answer");
    expect(runTranscript([earlier, prompt], [tool("toolu_1")])).toEqual([earlier, prompt, tool("toolu_1")]);
    expect(runTranscript([prompt], [])).toEqual([prompt]);
    expect(runTranscript(undefined, [prompt])).toEqual([prompt]);
  });
});

describe("approvals", () => {
  const request = { tool: "Bash", kind: "command" as const, toolUseId: "toolu_1", input: { command: "make test" }, command: { command: "make test" } };
  afterEach(() => vi.unstubAllGlobals());

  it("shows a waiting tool on its own call, with a form only for what needs one", () => {
    expect(pendingTools([{ id: "a1", request }])).toEqual([
      { approvalId: "a1", tool: "Bash", input: { command: "make test" }, toolCallId: "toolu_1" },
    ]);
    const question = { tool: "AskUserQuestion", kind: "question" as const, questions: [] };
    expect(pendingTools([{ id: "a2", request: question }])).toEqual([
      { approvalId: "a2", tool: "AskUserQuestion", kind: "question", request: question },
    ]);
    expect(pendingTools()).toEqual([]);
  });

  it("answers the approval, and reports a refusal", async () => {
    const fetcher = vi.fn().mockResolvedValueOnce(new Response("{}", { status: 202 }));
    fetcher.mockResolvedValueOnce(new Response("no longer waiting", { status: 409 }));
    vi.stubGlobal("fetch", fetcher);
    const event = { id: "e", kind: "tool" as const, approvalId: "a1" };
    await answerApproval("run 1", { event, allow: false, message: "use make lint" });
    expect(fetcher.mock.calls[0]?.[0]).toBe("/api/captain/prompt/runs/run%201/approvals/a1");
    expect(JSON.parse(fetcher.mock.calls[0]?.[1].body)).toEqual({ approved: false, reason: "use make lint" });
    await expect(answerApproval("run 1", { event, allow: true })).rejects.toThrow("no longer waiting");
  });
});
