import { useState, type ReactNode } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Button, Panel } from "@flanksource/clicky-ui/components";
import { Badge } from "@flanksource/clicky-ui/data";
import type {
  SpecRuntimeSandboxCatalog,
  SpecRuntimeSandboxKind,
} from "@flanksource/clicky-ui/ai";

import { GitAgentDeployModal } from "./GitAgentDeployModal";
import { GitAgentEnrollModal } from "./GitAgentEnrollModal";
import { GitAgentTasks } from "./GitAgentTasks";
import { GitAgentWhoami } from "./GitAgentWhoami";
import { SandboxCredentials } from "./SandboxCredentials";
import {
  fetchGitAgents,
  fetchSandboxCatalog,
  fetchSubstrateBackend,
  isDispatchable,
  isPending,
  revokeGitAgent,
  undeployGitAgent,
  type GitAgent,
  type SubstrateBackendView,
} from "./sandboxData";

/**
 * The name of the git-agent backend this page administers. The routes accept
 * any configured backend; the page shows the one named after the adapter kind,
 * which is what `captain sandbox git-agent` defaults to.
 */
const GIT_AGENT_BACKEND = "git-agent";

export function SandboxesPage() {
  const queryClient = useQueryClient();
  const [enrolling, setEnrolling] = useState(false);
  const [deploying, setDeploying] = useState(false);
  const [editing, setEditing] = useState<GitAgent | undefined>();

  const catalog = useQuery({
    queryKey: ["sandbox-catalog"],
    queryFn: fetchSandboxCatalog,
  });
  const agents = useQuery({
    queryKey: ["git-agents", GIT_AGENT_BACKEND],
    queryFn: () => fetchGitAgents(GIT_AGENT_BACKEND),
  });

  const refreshAgents = () =>
    void queryClient.invalidateQueries({
      queryKey: ["git-agents", GIT_AGENT_BACKEND],
    });

  return (
    <div className="h-full space-y-density-4 overflow-auto p-density-4">
      <Panel title="Sandbox backends">
        {catalog.error ? (
          <ErrorText error={catalog.error} />
        ) : (
          <SandboxKindTable
            kinds={catalog.data?.kinds ?? []}
            defaultSelector={catalog.data?.default}
          />
        )}
        {(catalog.data?.invalid?.length ?? 0) > 0 && (
          <div className="mt-density-3 space-y-1">
            {catalog.data?.invalid?.map((backend) => (
              <p
                key={backend.name}
                role="alert"
                className="text-xs text-destructive"
              >
                Backend <strong>{backend.name}</strong> is unusable:{" "}
                {backend.error}
              </p>
            ))}
          </div>
        )}
      </Panel>

      {substrateBackends(catalog.data).map((backend) => (
        <SubstrateBackendPanel key={backend} backend={backend} />
      ))}

      <Panel
        title="Remote git-agents"
        actions={
          <div className="flex gap-density-2">
            {/* Enroll prints a command to run elsewhere; deploy creates the
                machine here. Deploy leads because it is the whole job. */}
            <Button size="sm" onClick={() => setDeploying(true)}>
              Deploy agent
            </Button>
            <Button
              size="sm"
              variant="secondary"
              onClick={() => setEnrolling(true)}
            >
              Enroll existing host
            </Button>
          </div>
        }
      >
        {agents.error ? (
          <ErrorText error={agents.error} />
        ) : (
          <GitAgentTable
            agents={agents.data ?? []}
            loading={agents.isLoading}
            onEdit={setEditing}
            onChanged={refreshAgents}
          />
        )}
      </Panel>

      {/* Below the roster it serves: the Secret this publishes is what the
          deploy form's "Agent login Secret" names. */}
      <SandboxCredentials />

      <Panel title="Remote tasks">
        <GitAgentTasks />
      </Panel>

      <GitAgentDeployModal
        open={deploying}
        backend={GIT_AGENT_BACKEND}
        onClose={() => setDeploying(false)}
        onDeployed={refreshAgents}
      />
      {editing?.deployment && (
        <GitAgentDeployModal
          key={editing.name}
          open
          backend={GIT_AGENT_BACKEND}
          edit={{ name: editing.name, deployment: editing.deployment }}
          onClose={() => setEditing(undefined)}
          onDeployed={refreshAgents}
        />
      )}
      <GitAgentEnrollModal
        open={enrolling}
        backend={GIT_AGENT_BACKEND}
        onClose={() => setEnrolling(false)}
        onEnrolled={refreshAgents}
      />
    </div>
  );
}

function SandboxKindTable({
  kinds,
  defaultSelector,
}: {
  kinds: SpecRuntimeSandboxKind[];
  defaultSelector?: string | undefined;
}) {
  if (kinds.length === 0) {
    return (
      <p className="text-xs text-muted-foreground">No sandbox adapters.</p>
    );
  }
  return (
    <table className="w-full text-left text-xs">
      <thead className="text-muted-foreground">
        <tr>
          <Th>Kind</Th>
          <Th>Capabilities</Th>
          <Th>Runtime modes</Th>
          <Th>Configured backends</Th>
        </tr>
      </thead>
      <tbody>
        {kinds.map((kind) => (
          <tr key={kind.kind} className="border-t border-border align-top">
            <Td>
              <div className="flex items-center gap-density-2">
                <span className="font-medium">{kind.kind}</span>
                {defaultSelector === kind.kind && <Badge>default</Badge>}
              </div>
              <p className="text-muted-foreground">{kind.description}</p>
            </Td>
            <Td>
              <Chips values={kind.capabilities ?? []} empty="none" />
            </Td>
            <Td>
              <Chips values={kind.modes ?? []} empty="none" />
            </Td>
            <Td>
              {(kind.backends?.length ?? 0) === 0 ? (
                <span className="text-muted-foreground">—</span>
              ) : (
                <ul className="space-y-1">
                  {kind.backends?.map((backend) => (
                    <li
                      key={backend.name}
                      className="flex items-center gap-density-2"
                    >
                      <span className="font-mono">{backend.name}</span>
                      {defaultSelector === backend.name && (
                        <Badge>default</Badge>
                      )}
                      {(backend.agents?.length ?? 0) > 0 && (
                        <span className="text-muted-foreground">
                          {backend.agents?.length} agent
                          {backend.agents?.length === 1 ? "" : "s"}
                        </span>
                      )}
                    </li>
                  ))}
                </ul>
              )}
            </Td>
          </tr>
        ))}
      </tbody>
    </table>
  );
}

function GitAgentTable({
  agents,
  loading,
  onEdit,
  onChanged,
}: {
  agents: GitAgent[];
  loading: boolean;
  onEdit: (agent: GitAgent) => void;
  onChanged: () => void;
}) {
  const [busy, setBusy] = useState<string | undefined>();
  const [error, setError] = useState<string | undefined>();
  const [inspecting, setInspecting] = useState<string | undefined>();

  if (loading) {
    return <p className="text-xs text-muted-foreground">Loading agents…</p>;
  }
  if (agents.length === 0) {
    return (
      <p className="text-xs text-muted-foreground">
        No agents yet. Deploying one creates a sidecar on docker or kubernetes;
        enrolling one prints a join command to run on a host you already have.
      </p>
    );
  }

  const run = async (name: string, action: () => Promise<unknown>) => {
    setBusy(name);
    setError(undefined);
    try {
      await action();
      onChanged();
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : String(caught));
    } finally {
      setBusy(undefined);
    }
  };

  const revoke = (agent: GitAgent) => {
    // Revocation rewrites ~/.captain.yaml and takes effect for connections
    // established after it, so confirm before dropping a working agent.
    if (
      !window.confirm(
        `Revoke ${agent.name}? Its key is refused from now on and its token is revoked, ` +
          `but the machine keeps running — use Undeploy to remove it.`,
      )
    ) {
      return;
    }
    void run(agent.name, () =>
      revokeGitAgent({ backend: GIT_AGENT_BACKEND, name: agent.name }),
    );
  };

  const undeploy = (agent: GitAgent) => {
    const deployment = agent.deployment;
    if (!deployment) return;
    // Undeploy removes the workload and revokes the agent together. The state
    // volume is kept unless asked: it holds the agent's private key, so purging
    // it makes the agent unrecoverable rather than merely stopped.
    if (
      !window.confirm(
        `Undeploy ${agent.name}? This removes ${deployment.workload} from ` +
          `${deployment.target}${deployment.namespace ? ` (${deployment.namespace})` : ""}, ` +
          `revokes its key and token, and keeps the state volume.`,
      )
    ) {
      return;
    }
    void run(agent.name, () =>
      undeployGitAgent({ backend: GIT_AGENT_BACKEND, name: agent.name }),
    );
  };

  return (
    <div className="space-y-density-2">
      {error && (
        <p role="alert" className="text-xs text-destructive">
          {error}
        </p>
      )}
      <table className="w-full text-left text-xs">
        <thead className="text-muted-foreground">
          <tr>
            <Th>Agent</Th>
            <Th>Status</Th>
            <Th>Runs on</Th>
            <Th>Endpoint</Th>
            <Th>Added</Th>
            <Th> </Th>
          </tr>
        </thead>
        <tbody>
          {agents.map((agent) => (
            <AgentRows
              key={`${agent.name}-${agent.status}`}
              agent={agent}
              busy={busy === agent.name}
              inspecting={inspecting === agent.name}
              onInspect={() =>
                setInspecting((current) =>
                  current === agent.name ? undefined : agent.name,
                )
              }
              onEdit={() => onEdit(agent)}
              onUndeploy={() => undeploy(agent)}
              onRevoke={() => revoke(agent)}
            />
          ))}
        </tbody>
      </table>
    </div>
  );
}

function AgentRows({
  agent,
  busy,
  inspecting,
  onInspect,
  onEdit,
  onUndeploy,
  onRevoke,
}: {
  agent: GitAgent;
  busy: boolean;
  inspecting: boolean;
  onInspect: () => void;
  onEdit: () => void;
  onUndeploy: () => void;
  onRevoke: () => void;
}) {
  const inspectable =
    isDispatchable(agent) && agent.url?.toLowerCase().startsWith("https://");
  return (
    <>
      <tr className="border-t border-border">
        <Td>
          <span className="font-medium">{agent.name}</span>
        </Td>
        <Td>
          <AgentStatus agent={agent} />
        </Td>
        <Td>
          <AgentRuntime agent={agent} />
        </Td>
        <Td>
          <span className="font-mono">{agent.url ?? "—"}</span>
        </Td>
        <Td>
          {agent.addedAt ? new Date(agent.addedAt).toLocaleString() : "—"}
        </Td>
        <Td>
          <div className="flex justify-end gap-density-1">
            {inspectable && (
              <Button
                size="sm"
                variant="ghost"
                aria-label={`${inspecting ? "Hide" : "Inspect"} ${agent.name} runtimes`}
                onClick={onInspect}
              >
                {inspecting ? "Hide whoami" : "Whoami"}
              </Button>
            )}
            {agent.deployment?.config && (
              <Button
                size="sm"
                variant="ghost"
                disabled={busy}
                onClick={onEdit}
              >
                Edit
              </Button>
            )}
            {agent.deployment && (
              <Button
                size="sm"
                variant="ghost"
                disabled={busy}
                onClick={onUndeploy}
              >
                {busy ? "Working…" : "Undeploy"}
              </Button>
            )}
            {!isPending(agent) && !agent.deployment && (
              <Button
                size="sm"
                variant="ghost"
                disabled={busy}
                onClick={onRevoke}
              >
                {busy ? "Revoking…" : "Revoke"}
              </Button>
            )}
          </div>
        </Td>
      </tr>
      {inspecting && (
        <tr className="border-t border-border bg-muted/20">
          <td colSpan={6} className="px-density-3 py-density-3">
            <GitAgentWhoami backend={GIT_AGENT_BACKEND} agent={agent.name} />
          </td>
        </tr>
      )}
    </>
  );
}

/**
 * Where the sidecar runs, when captain placed it. An agent enrolled by hand
 * shows nothing — captain does not know, which is also why it cannot offer to
 * tear that one down.
 */
function AgentRuntime({ agent }: { agent: GitAgent }) {
  const deployment = agent.deployment;
  if (!deployment) {
    return <span className="text-muted-foreground">self-managed</span>;
  }
  return (
    <span>
      {deployment.target}
      {deployment.namespace && (
        <span className="text-muted-foreground"> / {deployment.namespace}</span>
      )}
    </span>
  );
}

function AgentStatus({ agent }: { agent: GitAgent }) {
  if (isPending(agent)) {
    return (
      <span className="text-muted-foreground">
        deployed — waiting to enroll
      </span>
    );
  }
  if (!isDispatchable(agent)) {
    return (
      <span className="text-amber-600 dark:text-amber-400">
        enrolled — not dispatchable (
        {agent.dispatchIssue ?? "missing dispatch credential"})
      </span>
    );
  }
  return <span>enrolled</span>;
}

/** The names of the configured substrate backends, in catalog order. */
function substrateBackends(catalog: SpecRuntimeSandboxCatalog | undefined) {
  const substrate = catalog?.kinds?.find((kind) => kind.kind === "substrate");
  return substrate?.backends?.map((backend) => backend.name) ?? [];
}

/**
 * A substrate backend, read-only: its settings in ~/.captain.yaml, and what its
 * cluster holds for it. The settings are edited in ~/.captain.yaml.
 */
function SubstrateBackendPanel({ backend }: { backend: string }) {
  const view = useQuery({
    queryKey: ["substrate-backend", backend],
    queryFn: () => fetchSubstrateBackend(backend),
  });
  return (
    <Panel
      title={`Substrate backend ${backend}`}
      actions={
        <Button
          size="sm"
          variant="secondary"
          disabled={view.isFetching}
          onClick={() => void view.refetch()}
        >
          Refresh
        </Button>
      }
    >
      {view.error ? (
        <ErrorText error={view.error} />
      ) : view.data ? (
        <SubstrateBackendDetails view={view.data} />
      ) : (
        <p className="text-xs text-muted-foreground">Reading the cluster…</p>
      )}
    </Panel>
  );
}

function SubstrateBackendDetails({ view }: { view: SubstrateBackendView }) {
  const template =
    typeof view.settings.template === "string"
      ? view.settings.template
      : undefined;
  const cluster = view.cluster;
  const templates = cluster?.templates ?? [];
  const environments = cluster?.environments ?? [];
  const workers = cluster?.workers ?? [];
  return (
    <div className="space-y-density-3 text-xs">
      <dl className="grid grid-cols-[max-content_1fr] gap-x-density-3 gap-y-1">
        {Object.entries(view.settings).map(([key, value]) => (
          <div key={key} className="contents">
            <dt className="text-muted-foreground">{key}</dt>
            <dd className="break-all font-mono">{settingText(value)}</dd>
          </div>
        ))}
      </dl>
      {view.error && <ErrorText error={view.error} />}
      {cluster && (
        <>
          {template && !templates.some((item) => item.name === template) && (
            <p role="alert" className="text-destructive">
              {`Template ${template} is not in atespace ${cluster.atespace}, so runs on this backend can't create their environment.`}
            </p>
          )}
          <section>
            <h4 className="mb-1 font-medium">
              {`Templates in ${cluster.atespace}`}
            </h4>
            <table className="w-full text-left">
              <thead className="text-muted-foreground">
                <tr>
                  <Th>Name</Th>
                  <Th>CPU</Th>
                  <Th>Memory</Th>
                  <Th>{""}</Th>
                </tr>
              </thead>
              <tbody>
                {templates.map((item) => (
                  <tr key={item.name} className="border-t border-border">
                    <Td>
                      <span className="font-mono">{item.name}</span>
                    </Td>
                    <Td>{`${cores(item.cpuMillicores)} CPU`}</Td>
                    <Td>{`${gibibytes(item.memoryBytes)} GiB`}</Td>
                    <Td>{item.name === template && <Badge>used by runs</Badge>}</Td>
                  </tr>
                ))}
              </tbody>
            </table>
          </section>
          <section>
            <h4 className="mb-1 font-medium">Environments</h4>
            {environments.length === 0 ? (
              <p className="text-muted-foreground">
                {`No environments in atespace ${cluster.atespace}.`}
              </p>
            ) : (
              <table className="w-full text-left">
                <thead className="text-muted-foreground">
                  <tr>
                    <Th>Name</Th>
                    <Th>Template</Th>
                    <Th>State</Th>
                    <Th>Created</Th>
                    <Th>Node</Th>
                  </tr>
                </thead>
                <tbody>
                  {environments.map((env) => (
                    <tr key={env.name} className="border-t border-border align-top">
                      <Td>
                        <span className="font-mono">{env.name}</span>
                      </Td>
                      <Td>{env.template ?? "—"}</Td>
                      <Td>
                        {env.state}
                        {env.crash && (
                          <p className="text-destructive">{env.crash}</p>
                        )}
                      </Td>
                      <Td>
                        {env.created
                          ? new Date(env.created).toLocaleString()
                          : "—"}
                      </Td>
                      <Td>{env.node ?? "—"}</Td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>
          <section>
            <h4 className="mb-1 font-medium">Workers</h4>
            {cluster.workersRestricted ? (
              <p className="text-muted-foreground">
                This backend lacks permission to list cluster workers.
              </p>
            ) : (
              <table className="w-full text-left">
                <thead className="text-muted-foreground">
                  <tr>
                    <Th>Name</Th>
                    <Th>Pool</Th>
                    <Th>Node</Th>
                    <Th>State</Th>
                    <Th>Environments</Th>
                    <Th>CPU</Th>
                    <Th>Memory</Th>
                  </tr>
                </thead>
                <tbody>
                  {workers.map((worker) => (
                    <tr key={worker.name} className="border-t border-border">
                      <Td>
                        <span className="font-mono">{worker.name}</span>
                      </Td>
                      <Td>{worker.pool}</Td>
                      <Td>{worker.node}</Td>
                      <Td>{worker.state}</Td>
                      <Td>{`${worker.allocated.actors} / ${worker.capacity.actors}`}</Td>
                      <Td>{`${cores(worker.allocated.cpuMillicores)} / ${cores(worker.capacity.cpuMillicores)} CPU`}</Td>
                      <Td>{`${gibibytes(worker.allocated.memoryBytes)} / ${gibibytes(worker.capacity.memoryBytes)} GiB`}</Td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </section>
        </>
      )}
    </div>
  );
}

/** A setting as ~/.captain.yaml spells it: a list of words joined, an entry's fields in a line. */
function settingText(value: unknown): string {
  if (Array.isArray(value)) {
    return value
      .map((item) => (typeof item === "object" ? settingText(item) : String(item)))
      .join(typeof value[0] === "object" ? "\n" : " ");
  }
  if (value && typeof value === "object") {
    return Object.entries(value)
      .map(([key, item]) => `${key}: ${settingText(item)}`)
      .join(" · ");
  }
  return String(value);
}

function cores(millicores: number) {
  return Number((millicores / 1000).toFixed(1));
}

function gibibytes(bytes: number) {
  return Number((bytes / 2 ** 30).toFixed(1));
}

function Chips({ values, empty }: { values: string[]; empty: string }) {
  if (values.length === 0) {
    return <span className="text-muted-foreground">{empty}</span>;
  }
  return (
    <ul className="flex flex-wrap gap-1">
      {values.map((value) => (
        <li
          key={value}
          className="rounded-full border border-border bg-muted px-2 py-0.5 font-mono text-[10px]"
        >
          {value}
        </li>
      ))}
    </ul>
  );
}

function Th({ children }: { children: ReactNode }) {
  return <th className="px-density-2 py-1 font-medium">{children}</th>;
}

function Td({ children }: { children: ReactNode }) {
  return <td className="px-density-2 py-1.5">{children}</td>;
}

function ErrorText({ error }: { error: unknown }) {
  return (
    <p role="alert" className="text-xs text-destructive">
      {error instanceof Error ? error.message : String(error)}
    </p>
  );
}
