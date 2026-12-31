import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { familiesFromRuntimeCatalog, type AIPromptRunValue } from "@flanksource/clicky-ui/ai";
import { ThemeProvider } from "@flanksource/clicky-ui/hooks";
import { SCRATCH_PROMPT } from "../promptDetailState";
import { BRANCHES, MODELS, MONITOR_FIXTURES, PLACE, PLACE_WITHOUT_GIT, PROMPT, PROMPTS, RUNTIMES, RUN_VALUE } from "./fixtures";
import RunFixturePage from "./RunFixturePage";
import { RunMonitor, type RunMonitorProps } from "./RunMonitor";
import { RunSetup, type RunSetupProps } from "./RunSetup";
import { withNewWorktree } from "./worktree";

afterEach(cleanup);

function baseProps(): RunSetupProps {
  return {
    place: PLACE,
    prompts: PROMPTS,
    prompt: PROMPT,
    onSelectPrompt: vi.fn(),
    value: RUN_VALUE,
    onChange: vi.fn(),
    editor: { models: MODELS, families: familiesFromRuntimeCatalog(RUNTIMES) },
    branches: BRANCHES,
    onPreview: vi.fn(),
    onRun: vi.fn(),
  };
}

function setup(overrides: Partial<RunSetupProps> = {}) {
  const props = { ...baseProps(), ...overrides };
  render(<RunSetup {...props} />, { wrapper: ThemeProvider });
  return props;
}

function monitor(name: string, overrides: Partial<RunMonitorProps> = {}) {
  render(<RunMonitor {...MONITOR_FIXTURES[name]!} {...overrides} />, { wrapper: ThemeProvider });
}

describe("RunSetup", () => {
  it("says where edits land and starts nothing by itself", () => {
    const props = setup();
    expect(screen.getByRole("radio", { name: /This checkout/ })).toBeChecked();
    expect(screen.getByText(/beside your 3 uncommitted changes/)).toBeInTheDocument();
    expect(props.onRun).not.toHaveBeenCalled();
  });

  it("asks for a kept worktree when one is chosen", () => {
    const props = setup();
    fireEvent.click(screen.getByRole("radio", { name: /New worktree/ }));
    const next = vi.mocked(props.onChange).mock.lastCall?.[0] as AIPromptRunValue;
    expect(next.spec?.setup?.checkout?.worktree).toMatchObject({ mode: "new", keep: true, uncommitted: "skip" });
    expect(next.variables).toEqual(RUN_VALUE.variables);
  });

  it("asks where to work once, not in the runtime bar as well", () => {
    const spec = withNewWorktree(RUN_VALUE.spec, PLACE.directory, { base: "", prefix: "captain", carryUncommitted: false });
    setup({ value: { ...RUN_VALUE, spec } });
    expect(screen.getByRole("radio", { name: /New worktree/ })).toBeChecked();
    expect(screen.queryByTitle(/^Source —/)).not.toBeInTheDocument();
  });

  it("offers no worktree outside a git repository", () => {
    setup({ place: PLACE_WITHOUT_GIT });
    expect(screen.getByText("Not a git repository")).toBeInTheDocument();
    expect(screen.queryByRole("radio", { name: /New worktree/ })).not.toBeInTheDocument();
  });

  it("cannot run a one-off prompt until it has text", () => {
    const props = setup({ prompt: SCRATCH_PROMPT, value: { spec: {} } });
    expect(screen.getByRole("button", { name: "Run" })).toBeDisabled();
    fireEvent.keyDown(screen.getByRole("main"), { key: "Enter", metaKey: true });
    expect(props.onRun).not.toHaveBeenCalled();
  });

  it("runs from the keyboard", () => {
    const props = setup();
    fireEvent.keyDown(screen.getByRole("main"), { key: "Enter", metaKey: true });
    expect(props.onRun).toHaveBeenCalledOnce();
  });

  it("blocks Run, but not a preview, while no model is configured", () => {
    const props = setup({ blocked: "No model configured." });
    expect(screen.getByText("No model configured.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Run" })).toBeDisabled();
    fireEvent.keyDown(screen.getByRole("main"), { key: "Enter", metaKey: true });
    expect(props.onRun).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Preview prompt" }));
    expect(props.onPreview).toHaveBeenCalledOnce();
  });

  it("says what the chosen runtime cannot do", () => {
    setup({ hint: "The agent can't ask you questions in api mode." });
    expect(screen.getByText(/can't ask you questions/)).toBeInTheDocument();
  });

  it.each(["starting", "previewing"] as const)("takes no second submit while %s", (busy) => {
    const props = setup({ [busy]: true });
    for (const name of [/Run$/, /Preview prompt/]) {
      expect(screen.getByRole("button", { name })).toBeDisabled();
    }
    fireEvent.keyDown(screen.getByRole("main"), { key: "Enter", metaKey: true });
    expect(props.onRun).not.toHaveBeenCalled();
  });

  it("labels Start from above its box, as its neighbour is", () => {
    setup({ value: { ...RUN_VALUE, spec: withNewWorktree(RUN_VALUE.spec, PLACE.directory, { base: "main", prefix: "captain", carryUncommitted: false }) } });
    const box = screen.getByRole("combobox", { name: "Start from" });
    const label = screen.getByText("Start from");
    expect(label.tagName).toBe("LABEL");
    expect(label).toHaveAttribute("for", box.id);
  });
});

const REQUIRED_PROMPT = {
  ...PROMPT,
  inputSchema: {
    type: "object",
    required: ["patch", "maxBodyLines"],
    properties: { patch: { type: "string" }, maxBodyLines: { type: "integer" } },
  },
};

describe("RunSetup with required variables left empty", () => {
  const MESSAGE = "Fill in patch and maxBodyLines";

  it.each([
    ["Run", () => fireEvent.click(screen.getByRole("button", { name: "Run" }))],
    ["Preview prompt", () => fireEvent.click(screen.getByRole("button", { name: "Preview prompt" }))],
    ["the keyboard", () => fireEvent.keyDown(screen.getByRole("main"), { key: "Enter", ctrlKey: true })],
  ])("asks for them on %s without calling the server", (_, submit) => {
    const props = setup({ prompt: REQUIRED_PROMPT, value: { ...RUN_VALUE, variables: {} } });
    submit();
    expect(screen.getByRole("alert")).toHaveTextContent(MESSAGE);
    expect(props.onRun).not.toHaveBeenCalled();
    expect(props.onPreview).not.toHaveBeenCalled();
    expect(screen.getByRole("textbox", { name: /^patch/ })).toHaveFocus();
  });

  it("focuses the first one still missing, and drops the message once all are filled", () => {
    const props = { ...baseProps(), prompt: REQUIRED_PROMPT, value: { ...RUN_VALUE, variables: { patch: "a.patch" } } };
    const view = render(<RunSetup {...props} />, { wrapper: ThemeProvider });
    fireEvent.click(screen.getByRole("button", { name: "Run" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Fill in maxBodyLines");
    expect(screen.getByRole("textbox", { name: /^maxBodyLines/ })).toHaveFocus();

    view.rerender(<RunSetup {...props} value={{ ...RUN_VALUE, variables: { patch: "a.patch", maxBodyLines: 0 } }} />);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole("button", { name: "Run" }));
    expect(props.onRun).toHaveBeenCalledOnce();
  });
});

describe("RunSetup preview", () => {
  let scrolled: ReturnType<typeof vi.fn>;
  const scrollIntoView = Element.prototype.scrollIntoView;
  const matchMedia = window.matchMedia;

  beforeEach(() => {
    scrolled = vi.fn();
    Element.prototype.scrollIntoView = function (this: Element, options) {
      scrolled(this.getAttribute("aria-label"), options);
    };
  });

  afterEach(() => {
    Element.prototype.scrollIntoView = scrollIntoView;
    window.matchMedia = matchMedia;
  });

  const heading = () => screen.getByRole("heading", { name: "Rendered prompt" });

  it("brings an arriving preview into view and focuses it, again when it is repeated", () => {
    const props = { ...baseProps(), previewing: true };
    const view = render(<RunSetup {...props} />, { wrapper: ThemeProvider });
    view.rerender(<RunSetup {...props} previewing={false} preview="Review it" />);
    expect(heading()).toHaveFocus();
    expect(scrolled).toHaveBeenCalledExactlyOnceWith("Rendered prompt", { block: "start", behavior: "smooth" });

    heading().blur();
    view.rerender(<RunSetup {...props} previewing preview="Review it" />);
    view.rerender(<RunSetup {...props} previewing={false} preview="Review it" />);
    expect(heading()).toHaveFocus();
    expect(scrolled).toHaveBeenCalledTimes(2);
  });

  it("leaves the page where it is when a repeated preview fails", () => {
    const props = { ...baseProps(), preview: "Review it" };
    const view = render(<RunSetup {...props} />, { wrapper: ThemeProvider });
    scrolled.mockClear();
    view.rerender(<RunSetup {...props} previewing />);
    view.rerender(<RunSetup {...props} previewing={false} error="render failed" />);
    expect(scrolled).not.toHaveBeenCalled();
  });

  it("does not animate the scroll for someone who asked for less motion", () => {
    window.matchMedia = (query) => ({ ...matchMedia(query), matches: query.includes("reduced-motion") });
    render(<RunSetup {...baseProps()} preview="Review it" />, { wrapper: ThemeProvider });
    expect(scrolled).toHaveBeenCalledWith("Rendered prompt", { block: "start", behavior: "auto" });
  });
});

describe("RunMonitor", () => {
  it.each(Object.keys(MONITOR_FIXTURES))("renders the %s state", (name) => {
    monitor(name);
    expect(screen.getByRole("heading", { level: 1, name: "review" })).toBeInTheDocument();
  });

  it("shows the changes since the run started in the Git tab", () => {
    monitor("checkout");
    fireEvent.click(screen.getByRole("tab", { name: /Git \(4\)/ }));
    const changes = screen.getByRole("region", { name: "Changes" });
    expect(within(changes).getByText(/session_deliver_retry\.go/)).toBeInTheDocument();
    expect(screen.getByText("Already changed before this run (3)")).toBeInTheDocument();
  });

  it("offers Finish only between turns", () => {
    const onFinish = vi.fn();
    monitor("idle", { onFinish });
    fireEvent.click(screen.getByRole("button", { name: "Finish" }));
    expect(onFinish).toHaveBeenCalledOnce();
    cleanup();
    monitor("running");
    expect(screen.queryByRole("button", { name: "Finish" })).not.toBeInTheDocument();
  });

  it("hands over to the terminal when the command ends with the run", () => {
    monitor("finished");
    expect(screen.getByText("Result returned to your terminal.")).toBeInTheDocument();
    expect(screen.getByText(/captain prompt run --resume/)).toBeInTheDocument();
    for (const name of ["Stop", "Finish", "New run"]) {
      expect(screen.queryByRole("button", { name })).not.toBeInTheDocument();
    }
  });

  it("opens the changes from the header, where the Git tab is folded away on a phone", () => {
    monitor("running");
    fireEvent.click(screen.getByRole("button", { name: /4 files changed/ }));
    const dialog = screen.getByRole("dialog", { name: "Changes" });
    expect(within(dialog).getByText(/session_deliver_retry\.go/)).toBeInTheDocument();
  });

  it.each([
    [true, ["Run 1 of 2", "Run 2 of 2"]],
    [false, []],
  ])("shows compared runs side by side when they fit: %s", (matches, regions) => {
    const original = window.matchMedia;
    window.matchMedia = (query) => ({ ...original(query), matches: matches && query.includes("min-width") });
    try {
      render(<RunFixturePage search="?fixture=compare" />, { wrapper: ThemeProvider });
      expect(screen.queryAllByRole("region", { name: /^Run \d of 2/ }).map((run) => run.getAttribute("aria-label"))).toEqual(regions);
      expect(screen.queryAllByRole("tablist", { name: "Compared models" })).toHaveLength(matches ? 0 : 1);
      expect(screen.getAllByRole("button", { name: "Theme" })).toHaveLength(1);
    } finally {
      window.matchMedia = original;
    }
  });

  it("offers another run when detached", () => {
    monitor("detached");
    expect(screen.getByRole("button", { name: "New run" })).toBeInTheDocument();
    expect(screen.queryByText(/your terminal/)).not.toBeInTheDocument();
  });

  it("hides the Git tab where there is no repository, and names the sandbox where there is one", () => {
    monitor("no-git");
    expect(screen.queryByRole("tab", { name: /^Git/ })).not.toBeInTheDocument();
    cleanup();
    monitor("sandbox");
    fireEvent.click(screen.getByRole("tab", { name: "Git" }));
    expect(screen.getByText("builder-1")).toBeInTheDocument();
  });
});
