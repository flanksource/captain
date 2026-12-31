import type { GitCommitItem, GitFileChangeItem } from "@flanksource/clicky-ui/data";

/** The directory `captain prompt run --ui` was started in. */
export type RunPlace = {
  directory: string;
  branch?: string;
  /** Uncommitted paths in the checkout before anything runs. */
  dirty: number;
  /** Why the directory has no git view: not a repository, or no commits yet. */
  gitUnavailable?: string;
};

/** Where a started run works, as its setup left it. */
export type RunWorkspace = {
  directory: string;
  branch?: string;
  /** The commit the run started from, and the branch it was on when known. */
  base?: { sha: string; branch?: string };
  /** Set when the run has a worktree of its own rather than the caller's checkout. */
  worktree?: { path: string; kept: boolean };
};

export type RunGitView =
  | { state: "loading" }
  | { state: "error"; message: string }
  /** The run works in a sandbox, whose tree this machine cannot read. */
  | { state: "sandbox"; name: string }
  | { state: "unavailable"; reason: string }
  | {
      state: "ready";
      changed: GitFileChangeItem[];
      commits: GitCommitItem[];
      /** Paths already changed in the checkout when the run started. */
      earlier: GitFileChangeItem[];
      /** Several runs share this checkout, so the changes are all of theirs. */
      combined?: boolean;
    };

export type RunPhase =
  | "starting"
  | "running"
  | "idle"
  | "finished"
  | "failed"
  | "stopped"
  /** The command that served the page has exited or cannot be reached. */
  | "disconnected"
  /** The server has no run under this id. */
  | "missing";

export type RunSummary = {
  title: string;
  phase: RunPhase;
  elapsed?: string;
  costUSD?: number;
};

/** Whether the command ends with the run's result, or keeps serving (`--detach`). */
export type RunExitMode = "result" | "detached";

export function isEnded(phase: RunPhase) {
  return phase === "finished" || phase === "failed" || phase === "stopped" || phase === "disconnected" || phase === "missing";
}

export function diffTotals(files: GitFileChangeItem[]) {
  return files.reduce(
    (total, file) => ({
      additions: total.additions + (file.additions ?? 0),
      deletions: total.deletions + (file.deletions ?? 0),
    }),
    { additions: 0, deletions: 0 },
  );
}
