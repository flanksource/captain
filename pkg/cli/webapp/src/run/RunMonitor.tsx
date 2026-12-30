import { useMemo, useState, type ReactNode } from "react";
import { Modal } from "@flanksource/clicky-ui/components";
import {
  SessionChatComposer,
  SessionInspector,
  type SessionChatComposerProps,
  type SessionInspectorHostTab,
  type SessionInspectorProps,
  type SessionPendingTool,
  type SessionToolDecision,
  type UnifiedSessionInput,
} from "@flanksource/clicky-ui/ai";
import { type GitCommitItem, type GitDiffLoader, type GitFileChangeItem } from "@flanksource/clicky-ui/data";
import { UiGitBranch } from "@flanksource/clicky-ui/icons";
import { GitPanel } from "./GitPanel";
import { MONITOR_WIDTH, PhaseDot, RunHeader } from "./RunHeader";
import { isEnded, type RunExitMode, type RunGitView, type RunPhase, type RunSummary, type RunWorkspace } from "./types";

export type RunMember = { id: string; label: string; phase: RunPhase };

export type RunMonitorProps = {
  run: RunSummary;
  workspace: RunWorkspace;
  git: RunGitView;
  session: UnifiedSessionInput;
  exitMode: RunExitMode;
  /** Why the run ended, when it failed. */
  error?: string;
  /** Why the page is not following a run that has not ended. */
  notice?: string;
  /** Continues the session from a terminal once the page can no longer. */
  resumeCommand?: string;
  chat?: SessionChatComposerProps;
  pendingTools?: readonly SessionPendingTool[];
  onDecision?: (decision: SessionToolDecision) => Promise<void> | void;
  onResolveApproval?: SessionInspectorProps["onResolveApproval"];
  loadDiff?: GitDiffLoader<GitFileChangeItem>;
  loadCommitDiff?: GitDiffLoader<GitCommitItem>;
  onStop?: () => void;
  onFinish?: () => void;
  onNewRun?: () => void;
  /** The runs of a comparison; the monitor shows the active one. */
  members?: readonly RunMember[];
  activeMember?: string;
  onSelectMember?: (id: string) => void;
  /** Off for all but one of the monitors shown side by side. */
  showTheme?: boolean;
};

export function RunMonitor({
  run,
  workspace,
  git,
  session,
  exitMode,
  error,
  notice,
  resumeCommand,
  chat,
  pendingTools,
  onDecision,
  onResolveApproval,
  loadDiff,
  loadCommitDiff,
  onStop,
  onFinish,
  onNewRun,
  members,
  activeMember,
  onSelectMember,
  showTheme = true,
}: RunMonitorProps) {
  const ended = isEnded(run.phase);
  // There is no run to start another after, or a command to wait for.
  const offerNewRun = run.phase === "missing" || (ended && exitMode === "detached" && run.phase !== "disconnected");
  const [showChanges, setShowChanges] = useState(false);
  const gitPanel = useMemo(
    () => (
      <GitPanel
        git={git}
        workspace={workspace}
        {...(loadDiff ? { loadDiff } : {})}
        {...(loadCommitDiff ? { loadCommitDiff } : {})}
      />
    ),
    [git, workspace, loadDiff, loadCommitDiff],
  );
  const hostTabs = useMemo<SessionInspectorHostTab[]>(
    () =>
      git.state === "unavailable"
        ? []
        : [
            {
              id: "git",
              label: git.state === "ready" && git.changed.length > 0 ? `Git (${git.changed.length})` : "Git",
              icon: UiGitBranch,
              content: gitPanel,
            },
          ],
    [git, gitPanel],
  );

  return (
    <div data-run-page className="flex h-dvh min-h-0 flex-col bg-background">
      <Modal open={showChanges} onClose={() => setShowChanges(false)} title="Changes" size="xl">
        {/* The panel brings its own padding, for the Git tab. */}
        <div className="-m-density-4">{gitPanel}</div>
      </Modal>
      <RunHeader
        run={run}
        workspace={workspace}
        git={git}
        showTheme={showTheme}
        onShowChanges={() => setShowChanges(true)}
        {...(!ended && onStop ? { onStop } : {})}
        {...(run.phase === "idle" && onFinish ? { onFinish } : {})}
        {...(offerNewRun && onNewRun ? { onNewRun } : {})}
      />
      {members && members.length > 1 && (
        <MemberTabs members={members} active={activeMember} onSelect={onSelectMember} />
      )}
      {ended && (
        <EndNotice
          phase={run.phase}
          exitMode={exitMode}
          workspace={workspace}
          {...(error ? { error } : {})}
          {...(resumeCommand ? { resumeCommand } : {})}
        />
      )}
      {notice && !ended && (
        <p role="status" className="shrink-0 border-b border-amber-500/50 bg-amber-500/10 py-density-3 text-sm">
          <span className={`block px-density-4 ${MONITOR_WIDTH}`}>{notice}</span>
        </p>
      )}
      {run.phase === "missing" && !session.messages?.length ? null : run.phase === "starting" ? (
        <p className="flex flex-1 items-center justify-center text-sm text-muted-foreground">
          Preparing the {workspace.worktree ? "worktree" : "directory"} and starting the agent…
        </p>
      ) : (
      <div className={`min-h-0 flex-1 ${MONITOR_WIDTH}`}>
        <SessionInspector
          key={activeMember ?? "run"}
          layout="compact"
          session={session}
          hostTabs={hostTabs}
          {...(onResolveApproval && !ended ? { onResolveApproval } : {})}
          transcriptProps={{
            defaultExpanded: false,
            ...(pendingTools ? { pendingTools } : {}),
            ...(onDecision ? { onPendingToolDecision: onDecision } : {}),
          }}
          {...(chat && !ended ? { composer: <SessionChatComposer {...chat} /> } : {})}
        />
      </div>
      )}
    </div>
  );
}

function MemberTabs({
  members,
  active,
  onSelect,
}: {
  members: readonly RunMember[];
  active?: string;
  onSelect?: (id: string) => void;
}) {
  return (
    <div className="shrink-0 border-b border-border">
      <div role="tablist" aria-label="Compared models" className={`flex gap-density-1 overflow-x-auto px-density-4 ${MONITOR_WIDTH}`}>
      {members.map((member) => (
        <button
          key={member.id}
          type="button"
          role="tab"
          aria-selected={member.id === active}
          onClick={() => onSelect?.(member.id)}
          className={`inline-flex shrink-0 items-center gap-density-2 border-b-2 px-density-2 py-density-2 text-sm ${
            member.id === active
              ? "border-primary font-medium text-foreground"
              : "border-transparent text-muted-foreground hover:text-foreground"
          }`}
        >
          <PhaseDot phase={member.phase} />
          {member.label}
        </button>
      ))}
      </div>
    </div>
  );
}

function EndNotice({
  phase,
  exitMode,
  workspace,
  error,
  resumeCommand,
}: {
  phase: RunPhase;
  exitMode: RunExitMode;
  workspace: RunWorkspace;
  error?: string;
  resumeCommand?: string;
}) {
  const failed = phase === "failed";
  return (
    <div
      role={failed ? "alert" : "status"}
      className={`shrink-0 border-b py-density-3 text-sm ${
        failed ? "border-destructive/40 bg-destructive/10" : "border-border bg-muted/40"
      }`}
    >
      <div className={`px-density-4 ${MONITOR_WIDTH}`}>
        <p className={failed ? "font-medium text-destructive" : "font-medium"}>{endHeadline(phase, exitMode)}</p>
        {error && <p className="mt-density-1 whitespace-pre-wrap text-destructive">{error}</p>}
        <dl className="mt-density-2 grid gap-density-1 text-xs text-muted-foreground">
          {workspace.worktree?.kept && <Detail term="Worktree kept at">{workspace.worktree.path}</Detail>}
          {resumeCommand && <Detail term="Continue with">{resumeCommand}</Detail>}
        </dl>
      </div>
    </div>
  );
}

function endHeadline(phase: RunPhase, exitMode: RunExitMode) {
  if (phase === "disconnected") return "The captain command has exited. This page no longer updates.";
  if (phase === "missing") return "This run was not found.";
  if (exitMode === "detached") {
    return { finished: "Run finished.", failed: "Run failed.", stopped: "Run stopped." }[phase as "finished"];
  }
  if (phase === "failed") return "Run failed. The error was returned to your terminal.";
  if (phase === "stopped") return "Run stopped. Your terminal has the control back.";
  return "Result returned to your terminal.";
}

function Detail({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="flex min-w-0 flex-wrap items-baseline gap-density-2">
      <dt>{term}</dt>
      <dd className="min-w-0 select-all break-all font-mono text-foreground">{children}</dd>
    </div>
  );
}
