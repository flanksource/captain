import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import {
  PromptRunEditor,
  type AIPromptRunValue,
  type PromptRunEditorProps,
} from "@flanksource/clicky-ui/ai";
import { Button, Combobox } from "@flanksource/clicky-ui/components";
import { CodeBlock } from "@flanksource/clicky-ui/data";
import type { PromptDetail, PromptSummary } from "../promptData";
import { SCRATCH_PROMPT, isScratchPrompt } from "../promptDetailState";
import { promptOptions } from "../promptWorkbenchHelpers";
import { normalizeObjectSchema } from "../promptWorkbenchApi";
import { fillInMessage, missingVariables, type MissingVariable } from "./requiredVariables";
import { SETUP_WIDTH, SetupHeader } from "./RunHeader";
import type { RunPlace } from "./types";
import { withNewWorktree, withoutWorktree, worktreeChoice } from "./worktree";

export type RunSetupProps = {
  place: RunPlace;
  prompts: PromptSummary[];
  prompt: PromptDetail;
  onSelectPrompt: (id: string) => void;
  value: AIPromptRunValue;
  onChange: (value: AIPromptRunValue) => void;
  /** Catalogs the editor renders from: models, families, presets, sandboxes… */
  editor: Omit<PromptRunEditorProps, "value" | "onChange" | "header" | "footer" | "variablesSchema">;
  branches: string[];
  /** What was changed so the run can start here, such as an unavailable mode. */
  notices?: string[];
  /** Why nothing can be run as it is; the prompt can still be previewed. */
  blocked?: string;
  /** What the chosen runtime cannot do on this page. */
  hint?: string;
  /** The last rendered prompt text, or why it could not be rendered or run. */
  preview?: string;
  error?: string;
  previewing?: boolean;
  starting?: boolean;
  onPreview: () => void;
  onRun: () => void;
};

export function RunSetup({
  place,
  prompts,
  prompt,
  onSelectPrompt,
  value,
  onChange,
  editor,
  branches,
  notices = [],
  blocked,
  hint,
  preview,
  error,
  previewing = false,
  starting = false,
  onPreview,
  onRun,
}: RunSetupProps) {
  const scratch = isScratchPrompt(prompt);
  const schema = scratch ? { type: "object" as const, properties: {} } : normalizeObjectSchema(prompt.inputSchema);
  const ready = !scratch || Boolean(value.spec?.prompt?.user?.trim());
  // One request at a time: finishing a preview would otherwise free the button of a run still starting.
  const busy = starting || previewing;
  const main = useRef<HTMLElement>(null);
  const missing = scratch ? [] : missingVariables(prompt, value, editor.presets);
  const [asked, setAsked] = useState(false);
  if (asked && missing.length === 0) setAsked(false);
  const alert = asked && missing.length > 0 ? fillInMessage(missing) : error;
  const rendered = useRevealedPreview(preview, previewing, error);

  function submit(send: () => void) {
    if (!ready || busy) return;
    if (missing.length === 0) return send();
    setAsked(true);
    focusFirstField(main.current, missing);
  }

  function runOnShortcut(event: KeyboardEvent) {
    if (event.key !== "Enter" || !(event.metaKey || event.ctrlKey)) return;
    event.preventDefault();
    if (!blocked) submit(onRun);
  }

  return (
    <div data-run-page className="flex h-dvh min-h-0 flex-col bg-background" onKeyDown={runOnShortcut}>
      <SetupHeader place={place} />
      <main ref={main} className="min-h-0 flex-1 overflow-auto">
        <div className={`space-y-density-4 px-density-4 py-density-6 ${SETUP_WIDTH}`}>
          <section className="space-y-density-1">
            <Combobox
              label="Prompt"
              value={prompt.id}
              onChange={onSelectPrompt}
              options={promptOptions([SCRATCH_PROMPT, ...prompts], prompt)}
              allowCustomValue={false}
              clearable={false}
              className="w-full"
            />
            {!scratch && (
              <p className="text-xs text-muted-foreground">
                {[prompt.description, prompt.relPath].filter(Boolean).join(" · ")}
              </p>
            )}
          </section>
          {notices.map((notice) => (
            <p key={notice} role="status" className="rounded-md border border-amber-500/50 bg-amber-500/10 p-density-3 text-sm">
              {notice}
            </p>
          ))}
          <PromptRunEditor
            key={prompt.id}
            {...editor}
            value={value}
            onChange={onChange}
            hideSource
            {...(schema ? { variablesSchema: schema } : {})}
            {...(scratch
              ? { promptLabel: "Prompt text", promptPlaceholder: "What should the agent do?" }
              : {
                  promptLabel: "Prompt text",
                  promptEditor: <PromptOverride name={prompt.name} value={value} onChange={onChange} />,
                })}
            footer={
              place.gitUnavailable ? undefined : (
                <WorkIn place={place} value={value} onChange={onChange} branches={branches} />
              )
            }
          />
          {preview !== undefined && (
            <section ref={rendered.section} aria-label="Rendered prompt" className="scroll-mt-density-4 space-y-density-2">
              <h2
                ref={rendered.heading}
                tabIndex={-1}
                className="rounded-sm text-sm font-semibold focus:outline-none focus-visible:ring-2 focus-visible:ring-ring"
              >
                Rendered prompt
              </h2>
              <CodeBlock language="markdown" source={preview} />
            </section>
          )}
        </div>
        {/* Follows a short form and sticks to the window under a long one. */}
        <footer className={`sticky bottom-0 z-10 bg-background px-density-4 ${SETUP_WIDTH}`}>
          <div className="space-y-density-2 border-t border-border pt-density-3 pb-[max(calc(var(--spacing-unit)*3),env(safe-area-inset-bottom))]">
            {alert && <p role="alert" className="whitespace-pre-wrap text-sm text-destructive">{alert}</p>}
            {blocked && <p role="status" className="text-sm">{blocked}</p>}
            {hint && !blocked && <p className="text-xs text-muted-foreground">{hint}</p>}
            <div className="flex items-center justify-end gap-density-2 pointer-coarse:[&>button]:h-11">
              <Button variant="outline" loading={previewing} disabled={!ready || starting} onClick={() => submit(onPreview)}>
                Preview prompt
              </Button>
              <Button loading={starting} disabled={!ready || previewing || Boolean(blocked)} onClick={() => submit(onRun)} title="⌘ Enter or Ctrl Enter">
                Run
              </Button>
            </div>
          </div>
        </footer>
      </main>
    </div>
  );
}

/**
 * Focuses the first field on the form that is still missing. The form exposes no
 * handle through the editor, so it is found by its label, among required controls.
 */
function focusFirstField(root: HTMLElement | null, missing: MissingVariable[]) {
  const titles = new Set(missing.map((field) => field.title));
  const control = Array.from(root?.querySelectorAll("label") ?? []).find(
    (label) =>
      titles.has(label.textContent?.replace(/\s*\*$/, "") ?? "") && label.control?.getAttribute("aria-required") === "true",
  )?.control;
  // Centred, clear of the sticky footer.
  control?.scrollIntoView({ block: "center" });
  control?.focus({ preventScroll: true });
}

/** Brings a preview that has just been answered above the sticky footer and focuses its heading. */
function useRevealedPreview(preview: string | undefined, previewing: boolean, error: string | undefined) {
  const section = useRef<HTMLElement>(null);
  const heading = useRef<HTMLHeadingElement>(null);
  const shown = useRef<string | undefined>(undefined);
  // The error on screen while a preview is in flight; a different one after means it failed.
  const awaiting = useRef<{ error: string | undefined } | undefined>(undefined);

  useEffect(() => {
    if (previewing) {
      awaiting.current = { error };
      return;
    }
    // A repeated preview can render the same text, so an answer counts as well as a change.
    const answered = awaiting.current !== undefined && awaiting.current.error === error;
    const changed = preview !== shown.current;
    awaiting.current = undefined;
    shown.current = preview;
    if (preview === undefined || !(changed || answered)) return;
    heading.current?.focus({ preventScroll: true });
    const still = window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    section.current?.scrollIntoView({ block: "start", behavior: still ? "auto" : "smooth" });
  }, [preview, previewing, error]);

  return { section, heading };
}

/** A saved prompt brings its own text; replacing it for one run is the exception. */
function PromptOverride({
  name,
  value,
  onChange,
}: {
  name: string;
  value: AIPromptRunValue;
  onChange: (value: AIPromptRunValue) => void;
}) {
  const text = value.spec?.prompt?.user ?? "";
  return (
    <details open={text !== "" ? true : undefined}>
      <summary className="cursor-pointer text-sm text-muted-foreground hover:text-foreground">
        {text ? `Replaced for this run` : `Uses the text of ${name}. Replace it for this run`}
      </summary>
      <textarea
        aria-label="Replacement prompt text"
        value={text}
        onChange={(event) =>
          onChange({ ...value, spec: { ...value.spec, prompt: { ...value.spec?.prompt, user: event.target.value } } })
        }
        spellCheck={false}
        className="mt-density-2 min-h-28 w-full resize-y rounded-md border border-border bg-background px-density-2 py-density-1 text-sm outline-none focus:ring-2 focus:ring-ring"
      />
    </details>
  );
}

function WorkIn({
  place,
  value,
  onChange,
  branches,
}: {
  place: RunPlace;
  value: AIPromptRunValue;
  onChange: (value: AIPromptRunValue) => void;
  branches: string[];
}) {
  const name = useId();
  const startFrom = useId();
  const choice = worktreeChoice(value.spec);
  const current = choice ?? { base: "", prefix: "captain", carryUncommitted: false };
  const update = (patch: Partial<typeof current>) =>
    onChange({ ...value, spec: withNewWorktree(value.spec, place.directory, { ...current, ...patch }) });

  return (
    <fieldset className="space-y-density-2">
      {/* As the editor's own section headings. */}
      <legend className="mb-density-2 text-xs font-semibold uppercase tracking-wide text-muted-foreground">Work in</legend>
      <Choice
        name={name}
        checked={!choice}
        onSelect={() => onChange({ ...value, spec: withoutWorktree(value.spec) })}
        label="This checkout"
        help={checkoutHelp(place)}
      />
      <Choice
        name={name}
        checked={Boolean(choice)}
        onSelect={() => update({})}
        label="New worktree"
        help="Edits land on a new branch in a separate directory, which is kept when the run ends."
      >
        {choice && (
          <div className="grid gap-density-3 sm:grid-cols-2">
            <div className="space-y-1 text-sm">
              <label htmlFor={startFrom} className="block text-xs font-medium text-muted-foreground">Start from</label>
              <Combobox
                id={startFrom}
                ariaLabel="Start from"
                value={choice.base}
                onChange={(base) => update({ base })}
                options={branches.map((branch) => ({ value: branch, label: branch }))}
                placeholder={place.branch ? `${place.branch} (current)` : "Current commit"}
                className="w-full"
              />
            </div>
            <label className="space-y-1 text-sm">
              <span className="block text-xs font-medium text-muted-foreground">Branch name prefix</span>
              <input
                value={choice.prefix}
                onChange={(event) => update({ prefix: event.target.value })}
                spellCheck={false}
                className="h-9 w-full rounded-md border border-border bg-background px-density-2 font-mono text-sm outline-none focus:ring-2 focus:ring-ring"
              />
            </label>
            {place.dirty > 0 && (
              <label className="flex items-center gap-density-2 text-sm sm:col-span-2">
                <input
                  type="checkbox"
                  checked={choice.carryUncommitted}
                  onChange={(event) => update({ carryUncommitted: event.target.checked })}
                />
                Copy your {place.dirty} uncommitted {place.dirty === 1 ? "change" : "changes"} into it
              </label>
            )}
          </div>
        )}
      </Choice>
    </fieldset>
  );
}

function checkoutHelp(place: RunPlace) {
  if (place.dirty === 0) return `Edits land in ${place.directory}.`;
  return `Edits land in ${place.directory}, beside your ${place.dirty} uncommitted ${place.dirty === 1 ? "change" : "changes"}.`;
}

function Choice({
  name,
  checked,
  onSelect,
  label,
  help,
  children,
}: {
  name: string;
  checked: boolean;
  onSelect: () => void;
  label: string;
  help: string;
  children?: ReactNode;
}) {
  return (
    <div className={`rounded-md border p-density-3 ${checked ? "border-primary" : "border-border"}`}>
      <label className="flex cursor-pointer items-start gap-density-2">
        <input type="radio" name={name} checked={checked} onChange={onSelect} className="mt-0.5" />
        <span className="min-w-0">
          <span className="block text-sm font-medium">{label}</span>
          <span className="block break-words text-xs text-muted-foreground">{help}</span>
        </span>
      </label>
      {children && <div className="mt-density-3 pl-6">{children}</div>}
    </div>
  );
}
