import type { ReactNode } from "react";
import {
  GitCommitList,
  GitFileList,
  type GitCommitItem,
  type GitDiffLoader,
  type GitFileChangeItem,
} from "@flanksource/clicky-ui/data";
import { WorkspaceOrigin } from "./RunHeader";
import type { RunGitView, RunWorkspace } from "./types";

/** What the run did to its working tree: read-only, newest state only. */
export function GitPanel({
  git,
  workspace,
  loadDiff,
  loadCommitDiff,
}: {
  git: RunGitView;
  workspace: RunWorkspace;
  loadDiff?: GitDiffLoader<GitFileChangeItem>;
  loadCommitDiff?: GitDiffLoader<GitCommitItem>;
}) {
  if (git.state === "loading") return <Note>Reading the working tree…</Note>;
  if (git.state === "error") {
    return <p role="alert" className="p-density-4 text-sm text-destructive">{git.message}</p>;
  }
  if (git.state === "sandbox") {
    return (
      <Note>
        This run works in the sandbox <strong className="text-foreground">{git.name}</strong>. Its changes stay there,
        so they are not shown here.
      </Note>
    );
  }
  if (git.state === "unavailable") return <Note>{git.reason}</Note>;

  const { changed, commits, earlier, combined } = git;
  return (
    <div className="space-y-density-4 p-density-4">
      {workspace.branch && (
        <p className="flex min-w-0 flex-wrap gap-density-2 text-xs text-muted-foreground sm:hidden">
          <WorkspaceOrigin workspace={workspace} />
        </p>
      )}
      <section aria-label="Changes" className="space-y-density-2">
        <h2 className="text-sm font-semibold">
          {combined ? "Changed since these runs started" : "Changed since this run started"}
        </h2>
        {combined ? (
          <p className="text-xs text-muted-foreground">
            The compared models share this checkout, so their changes cannot be told apart. Run each in a new worktree to
            separate them.
          </p>
        ) : !workspace.worktree ? (
          <p className="text-xs text-muted-foreground">Includes edits you make in this checkout while the run is going.</p>
        ) : null}
        <GitFileList files={changed} emptyLabel="No files changed yet." {...(loadDiff ? { loadDiff } : {})} />
      </section>

      {commits.length > 0 && (
        <section aria-label="Commits" className="space-y-density-2">
          <h2 className="text-sm font-semibold">Commits ({commits.length})</h2>
          <GitCommitList commits={commits} {...(loadCommitDiff ? { loadDiff: loadCommitDiff } : {})} />
        </section>
      )}

      {earlier.length > 0 && (
        <details>
          <summary className="cursor-pointer text-sm text-muted-foreground hover:text-foreground">
            Already changed before this run ({earlier.length})
          </summary>
          <div className="mt-density-2">
            <GitFileList files={earlier} />
          </div>
        </details>
      )}
    </div>
  );
}

function Note({ children }: { children: ReactNode }) {
  return <p className="p-density-4 text-sm text-muted-foreground">{children}</p>;
}
