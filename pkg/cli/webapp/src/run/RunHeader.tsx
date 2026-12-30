import type { ReactNode } from "react";
import { Button, ThemeSwitcher } from "@flanksource/clicky-ui/components";
import { DiffStat, Icon } from "@flanksource/clicky-ui/data";
import { UiFolder, UiGitBranch } from "@flanksource/clicky-ui/icons";
import {
  diffTotals,
  type RunGitView,
  type RunPhase,
  type RunPlace,
  type RunSummary,
  type RunWorkspace,
} from "./types";

const PHASE: Record<RunPhase, { label: string; dot: string }> = {
  starting: { label: "Starting", dot: "bg-blue-500 animate-pulse" },
  running: { label: "Running", dot: "bg-blue-500 animate-pulse" },
  idle: { label: "Waiting for you", dot: "bg-amber-500" },
  finished: { label: "Finished", dot: "bg-green-500" },
  failed: { label: "Failed", dot: "bg-destructive" },
  stopped: { label: "Stopped", dot: "bg-muted-foreground" },
  disconnected: { label: "Disconnected", dot: "bg-muted-foreground" },
  missing: { label: "Not found", dot: "bg-muted-foreground" },
};

export function PhaseDot({ phase }: { phase: RunPhase }) {
  return <span aria-hidden className={`size-2 shrink-0 rounded-full ${PHASE[phase].dot}`} />;
}

/** The width every part of the monitor shares, so they line up on a wide screen. */
export const MONITOR_WIDTH = "mx-auto w-full max-w-[69rem]";
export const SETUP_WIDTH = "mx-auto w-full max-w-3xl";

function Bar({ width, children, second }: { width: string; children: ReactNode; second: ReactNode }) {
  return (
    <header className="shrink-0 border-b border-border bg-card py-density-2">
      <div className={`px-density-4 ${width}`}>
        <div className="flex min-w-0 items-center gap-x-density-3">{children}</div>
        <div className="mt-density-1 flex min-w-0 items-center gap-x-density-3 text-xs text-muted-foreground">
          {second}
        </div>
      </div>
    </header>
  );
}

function Theme() {
  return <ThemeSwitcher triggerClassName="size-8 pointer-coarse:size-11" />;
}

function Branch({ name }: { name: string }) {
  return (
    <span className="inline-flex min-w-0 items-center gap-density-1 text-foreground sm:max-w-[60%] sm:shrink-0" title={name}>
      <Icon icon={UiGitBranch} className="size-3.5 shrink-0" />
      <span className="truncate font-mono">{name}</span>
    </span>
  );
}

/** Loses the start of a long path: the end is what tells directories apart. */
function Directory({ path, className = "" }: { path: string; className?: string }) {
  return (
    <span className={`inline-flex min-w-0 items-center gap-density-1 ${className}`} title={path}>
      <Icon icon={UiFolder} className="size-3.5 shrink-0" />
      <span dir="rtl" className="truncate text-left font-mono"><bdi dir="ltr">{path}</bdi></span>
    </span>
  );
}

export function SetupHeader({ place }: { place: RunPlace }) {
  return (
    <Bar
      width={SETUP_WIDTH}
      second={
        <>
          <Directory path={place.directory} className={place.branch ? "max-sm:hidden" : ""} />
          {place.branch && <Branch name={place.branch} />}
          <span className="shrink-0">{place.gitUnavailable ?? uncommitted(place.dirty)}</span>
        </>
      }
    >
      <h1 className="text-sm font-semibold">Run a prompt</h1>
      <div className="ml-auto"><Theme /></div>
    </Bar>
  );
}

function uncommitted(count: number) {
  if (count === 0) return "No uncommitted changes";
  return `${count} uncommitted ${count === 1 ? "change" : "changes"}`;
}

/** Status, runtime and controls, with where the run works on the second line. */
export function RunHeader({
  run,
  workspace,
  git,
  showTheme,
  onShowChanges,
  onStop,
  onFinish,
  onNewRun,
}: {
  run: RunSummary;
  workspace: RunWorkspace;
  git: RunGitView;
  showTheme: boolean;
  onShowChanges: () => void;
  onStop?: () => void;
  onFinish?: () => void;
  onNewRun?: () => void;
}) {
  return (
    <Bar
      width={MONITOR_WIDTH}
      // A run that does not exist works nowhere.
      second={run.phase === "missing" ? null : <WorkspaceLine workspace={workspace} git={git} onShowChanges={onShowChanges} />}
    >
      <h1 className="min-w-0 truncate text-sm font-semibold">{run.title}</h1>
      <span role="status" className="inline-flex shrink-0 items-center gap-density-1 text-xs">
        <PhaseDot phase={run.phase} />
        {PHASE[run.phase].label}
        {run.elapsed && <span className="tabular-nums text-muted-foreground">{run.elapsed}</span>}
      </span>
      {run.costUSD !== undefined && (
        <span className="text-xs tabular-nums text-muted-foreground">${run.costUSD.toFixed(2)}</span>
      )}
      <div className="ml-auto flex shrink-0 items-center gap-density-2 pointer-coarse:[&>button]:h-11">
        {onStop && <Button size="sm" variant="outline" onClick={onStop}>Stop</Button>}
        {onFinish && <Button size="sm" onClick={onFinish}>Finish</Button>}
        {onNewRun && <Button size="sm" onClick={onNewRun}>New run</Button>}
        {showTheme && <Theme />}
      </div>
    </Bar>
  );
}

/** One line on a phone, where the base and directory move to the changes view. */
function WorkspaceLine({
  workspace,
  git,
  onShowChanges,
}: {
  workspace: RunWorkspace;
  git: RunGitView;
  onShowChanges: () => void;
}) {
  const { branch, worktree } = workspace;
  return (
    <>
      {branch && <Branch name={branch} />}
      <span className="shrink-0">{worktree ? "New worktree" : "This checkout"}</span>
      <WorkspaceOrigin workspace={workspace} className={branch ? "max-sm:hidden" : ""} />
      {/* The inspector folds its tabs away on a narrow window; this stays in view. */}
      {git.state === "ready" && git.changed.length > 0 && (
        <button
          type="button"
          onClick={onShowChanges}
          className="relative ml-auto inline-flex shrink-0 items-center gap-density-1 rounded-sm text-foreground underline decoration-muted-foreground/50 underline-offset-2 hover:decoration-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring pointer-coarse:after:absolute pointer-coarse:after:-inset-y-3.5 pointer-coarse:after:inset-x-0 pointer-coarse:after:content-['']"
        >
          {git.changed.length} {git.changed.length === 1 ? "file" : "files"}
          <span className="max-sm:sr-only">changed</span>
          <DiffStat {...diffTotals(git.changed)} bars={false} />
        </button>
      )}
    </>
  );
}

/** The commit a run started from and the directory it works in. */
export function WorkspaceOrigin({ workspace, className = "" }: { workspace: RunWorkspace; className?: string }) {
  const { base, directory, worktree } = workspace;
  return (
    <>
      {base && (
        <span className={`shrink-0 ${className}`}>
          from <span className="font-mono">{base.branch ? `${base.branch}@` : ""}{base.sha.slice(0, 7)}</span>
        </span>
      )}
      <Directory path={worktree?.path ?? directory} className={className} />
    </>
  );
}
