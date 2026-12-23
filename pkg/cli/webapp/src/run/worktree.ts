import type { AIPromptRunValue } from "@flanksource/clicky-ui/ai";

type RunSpec = NonNullable<AIPromptRunValue["spec"]>;

export type WorktreeChoice = {
  /** Branch the new worktree starts from; empty means the checkout's HEAD. */
  base: string;
  /** Leading path of the generated branch name (`<prefix>/<id>`). */
  prefix: string;
  /** Copy the checkout's uncommitted changes into the new worktree. */
  carryUncommitted: boolean;
};

/** The new worktree a spec asks for; undefined when the run uses the checkout itself. */
export function worktreeChoice(spec: RunSpec | undefined): WorktreeChoice | undefined {
  const worktree = spec?.setup?.checkout?.worktree;
  if (worktree?.mode !== "new") return undefined;
  return {
    base: worktree.base ?? "",
    prefix: worktree.prefix ?? "",
    carryUncommitted: worktree.uncommitted === "clone",
  };
}

/**
 * Runs in a new worktree of the repository holding `directory`. It is kept when
 * the run ends: a chat commits nothing, and removing the worktree with it would
 * discard the agent's edits.
 */
export function withNewWorktree(
  spec: RunSpec | undefined,
  directory: string,
  choice: WorktreeChoice,
): RunSpec {
  return {
    ...spec,
    setup: {
      ...spec?.setup,
      checkout: {
        ...spec?.setup?.checkout,
        mode: "local",
        path: directory,
        worktree: {
          mode: "new",
          keep: true,
          uncommitted: choice.carryUncommitted ? "clone" : "skip",
          ...(choice.base ? { base: choice.base } : {}),
          ...(choice.prefix ? { prefix: choice.prefix } : {}),
        },
      },
    },
  };
}

/** Runs in the checkout itself, leaving the rest of the setup as it was. */
export function withoutWorktree(spec: RunSpec | undefined): RunSpec {
  const { checkout: _checkout, ...setup } = spec?.setup ?? {};
  const { setup: _setup, ...rest } = spec ?? {};
  return Object.keys(setup).length > 0 ? { ...rest, setup } : rest;
}
