package rootcmd

import (
	"context"
	"fmt"
	"os"
	"reflect"

	"github.com/flanksource/captain/pkg/cli"
	"github.com/flanksource/captain/pkg/gitagent"
	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/extensions"
	"github.com/flanksource/clicky/flags"
	"github.com/flanksource/clicky/mcp"
	"github.com/flanksource/commons/properties"
	"github.com/spf13/cobra"
)

// Main runs the captain command line against os.Args[1:] and returns the
// process exit code. cmd/captain calls it, and so does the pkg/cli e2e test
// binary when it re-executes itself as captain.
func Main(info BuildInfo) int {
	err := New(info).Execute()
	// Flush before exiting: PersistentPostRun does not run when a command
	// fails, and a failed run is the one whose HAR you want.
	cli.FlushHAR()
	cli.FlushTelemetry()
	if err != nil {
		return 1
	}
	return 0
}

// New assembles the whole CLI. It is separate from Main so tests can
// inspect the real command tree — notably that host-administering commands stay
// out of the REST executor (see the MarkLocalOnly calls below).
func New(info BuildInfo) *cobra.Command {
	rootCmd := &cobra.Command{
		Use:   "captain",
		Short: "Search and analyze Claude Code tool use history",
		Long:  "Search Claude Code session history by tool, category, file path, or time range. When stdin is piped, transcripts can be streamed in directly (e.g. 'cat session.jsonl | captain'). All other commands are available as subcommands.",
		// Cobra dumps the full usage block by default whenever any RunE
		// returns an error. For runtime errors (parse failures, network
		// errors, etc.) the help text is just noise and buries the real
		// message. Setting SilenceUsage on the root makes every subcommand
		// respect it (cobra walks up the tree), so a runtime error from any
		// command prints just the error.
		SilenceUsage: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			clicky.Flags.UseFlags()
			// A malformed -Phttp.har.level is a hard stop rather than a run
			// that silently captures nothing.
			if err := cli.EnableHTTPWireLogging(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			// Every model/effort resolution path reads a process-wide opt-out set;
			// a malformed config is a hard stop rather than a silent full catalog.
			if err := cli.InstallDisabledSelections(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			// The configured fixture runner claims the `fixture` verifier before
			// any command can build verify hooks: a workflow declaring a fixture
			// must dispatch it, never fall through to an empty hook list.
			if err := cli.InstallFixtureVerifier(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			// A configured collector that cannot be set up is a hard stop rather
			// than a run whose traces silently go nowhere.
			if err := cli.InitTelemetry(cmd.Context()); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			// Bind the database context every command reads from, so an unknown
			// --context fails before the command runs rather than at first query.
			name, err := cli.ResolveDatabaseContextName(cmd.Context())
			if err != nil {
				return err
			}
			cmd.SetContext(cli.ContextWithDatabaseContext(cmd.Context(), name))
			return nil
		},
	}
	ConfigureVersion(rootCmd, info)

	clicky.BindAllFlagsToCommand(rootCmd, "format")
	cli.BindDatabaseFlags(rootCmd.PersistentFlags())
	cli.BindTelemetryFlags(rootCmd.PersistentFlags())
	// Bind commons' -P/--properties flag so per-subsystem log levels and HTTP
	// wire logging can be toggled, e.g. -Plog.level.http=trace or
	// -Phttp.log.base-level=info.
	properties.BindFlags(rootCmd.PersistentFlags())

	// Document those properties where they are discoverable: appended to the
	// root --help, after the flags they complement.
	InstallRootHelp(rootCmd)

	// Bind HistoryOptions directly on rootCmd so 'captain' IS 'captain history'.
	// All history flags (--tool, --category, --since, --limit, -f, ...) work
	// at the root. RunHistory auto-detects piped stdin when File is empty.
	bindHistoryAtRoot(rootCmd)

	// Backwards-compat alias: `captain history ...` keeps working by
	// stripping the leading "history" arg and re-dispatching through root.
	historyAlias := &cobra.Command{
		Use:                "history",
		Short:              "Alias for the root command (kept for backwards compatibility)",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(c *cobra.Command, args []string) error {
			rootCmd.SetArgs(args)
			return rootCmd.Execute()
		},
	}
	rootCmd.AddCommand(historyAlias)

	infoCmd := clicky.AddNamedCommandWithContext("info", rootCmd, cli.InfoOptions{}, cli.RunInfo)
	infoCmd.Short = "Show the current agent session or discovered project sessions"
	infoCmd.Long = "Detect the current Codex, Claude, Gemini, or Captain session from its environment, including matching Captain database sessions. Explicit discovery flags show project session history instead."

	costCmd := clicky.AddNamedCommandWithContext("cost", rootCmd, cli.CostOptions{}, cli.RunCost)
	costCmd.Short = "Show token usage and estimated costs"
	costCmd.Long = "Display token consumption (input, output, cache read/write) and estimated costs across Claude Code sessions."

	changesCmd := clicky.AddNamedCommand("changes", rootCmd, cli.ChangesOptions{}, cli.RunChanges)
	changesCmd.Short = "List files modified by a session"
	changesCmd.Long = "List the files written or edited during a Claude Code or Codex session. Pass --session-id to target a specific session; otherwise the most recent session in the current directory is used."

	planCmd := clicky.AddNamedCommand("plan", rootCmd, cli.PlanOptions{}, cli.RunPlan)
	planCmd.Short = "Show the exit-plan-mode plan for a session"
	planCmd.Long = "Determine the plan file path and content for a Claude Code or Codex session. Pass a session ID (exact or prefix) to target a specific session; otherwise the most recent session with a plan in the current directory is used. Claude plans resolve to a ~/.claude/plans/<slug>.md file; Codex plans are inline update_plan checklists. Use --path to print only the plan file path."

	contextsCmd := clicky.AddNamedCommandWithContext("contexts", rootCmd, cli.ContextsOptions{}, cli.RunContexts)
	contextsCmd.Short = "List the databases captain can read"
	contextsCmd.Long = "List the configured database contexts. Only the default context is monitored and written to; every other context is read-only and is selected per command with --context or per browser session from the UI's project picker. Pass --check to connect to each one and report whether it is reachable."

	sessionsCmd := &cobra.Command{Use: "sessions", Short: "Browse Claude and Codex sessions"}
	rootCmd.AddCommand(sessionsCmd)
	clicky.AddNamedCommandWithContext("list", sessionsCmd, cli.SessionListOptions{}, cli.RunSessionList).Short = "List discovered sessions"
	clicky.AddNamedCommandWithContext("live", sessionsCmd, cli.SessionListOptions{}, func(ctx context.Context, opts cli.SessionListOptions) (cli.SessionLiveResult, error) {
		opts.Live = true
		result, err := cli.RunSessionList(ctx, opts)
		return cli.SessionLiveResult(result), err
	}).Short = "List sessions with live process health"
	clicky.AddNamedCommandWithContext("get", sessionsCmd, cli.SessionGetOptions{}, cli.RunSessionGet).Short = "Show a session transcript"
	clicky.AddNamedCommandWithContext("tokens", sessionsCmd, cli.SessionTokensOptions{}, cli.RunSessionTokens).Short = "Size canonical transcript rows without changing recorded usage"
	deliverCmd := clicky.AddNamedCommandWithContext("deliver", sessionsCmd, cli.SessionDeliverOptions{}, cli.RunSessionDeliver)
	deliverCmd.Short = "Send a message into a live session through its own channel"
	requestsCmd := clicky.AddNamedCommandWithContext("requests", sessionsCmd, cli.SessionRequestsOptions{}, cli.RunSessionRequests)
	requestsCmd.Short = "List the approvals and questions a session captain runs is waiting on"
	requestsCmd.Long = "Read the pending tool approvals, questions and elicitations of a claude agent or codex session captain runs, from the control socket recorded in its session state file. Each has an id to pass to 'captain sessions answer'."
	answerCmd := clicky.AddNamedCommandWithContext("answer", sessionsCmd, cli.SessionAnswerOptions{}, cli.RunSessionAnswer)
	answerCmd.Short = "Answer a pending approval or question of a session captain runs"
	answerCmd.Long = "Answer --request over the session's control socket: --allow approves (without it the request is denied with --message), --answer INDEX=VALUE answers a question, --input supplies an elicitation form's JSON. The first answer wins, whether given here, at the terminal or from the dashboard; a durable approval records it."
	deliverCmd.Long = "Deliver --text into a running claude or codex session. A session captain runs gets it steered into its running turn over its control socket. Otherwise, a session running captain-hook gets the message in its captain inbox, pushed over Claude Code's messaging socket or left for its armed waiter or next prompt; otherwise `codex queue` or cmux's agent inbox carries it. The result names every channel passed over and why. The session must be live; it is never resumed in a second process. A session synced from an Amp thread is sent the message through Amp's API."

	ampCmd := &cobra.Command{Use: "amp", Short: "List and start Amp orb threads"}
	ampCmd.Long = "Amp orb threads, through Amp's Threads HTTP API with the access token saved by `captain configure amp` (or AMP_API_KEY). The monitor mirrors the account's threads into sessions, and `captain sessions deliver` sends a follow-up to one."
	rootCmd.AddCommand(ampCmd)
	clicky.AddNamedCommandWithContext("threads", ampCmd, cli.AmpThreadsOptions{}, cli.RunAmpThreads).Short = "List your Amp threads"
	clicky.AddNamedCommandWithContext("new", ampCmd, cli.AmpNewOptions{}, cli.RunAmpNew).Short = "Start an Amp orb thread"

	rootCmd.AddCommand(cli.NewBrowserCommand())
	RegisterLintCommand(rootCmd, isStdinAvailable)

	psCmd := clicky.AddNamedCommandWithContext("ps", rootCmd, cli.PSOptions{}, cli.RunPS)
	psCmd.Short = "List live agent sessions, or inspect specific process IDs"
	psCmd.Long = "Detect running claude/codex agent processes (via ps + lsof), resolve each one's session id, sub-agent ids, cmux surface (from CMUX_* env vars), and last activity, then augment with cached token/cost/context data. Only currently-active sessions are listed.\n\nGiven one or more PIDs, captain inspects exactly those processes instead of scanning, and reports each one whether or not it is an agent — an agent-browser daemon, a session that was never ingested, or any other process. Inspection surfaces the process runtime (command, cwd, parent, memory, full environment) alongside whatever the database and on-disk transcript know about it. A PID that is not running is an error."
	clicky.AddNamedCommandWithContext("ps", sessionsCmd, cli.PSOptions{}, cli.RunPS).Short = psCmd.Short

	// A separate namespace from `sandbox presets`, which already owns that word
	// for container presets. Read-only: it prints the declared capability table
	// and probes nothing.
	permissionsCmd := &cobra.Command{
		Use:   "permissions",
		Short: "Inspect what each runtime can do with a permissions block",
	}
	rootCmd.AddCommand(permissionsCmd)
	clicky.AddNamedCommand("matrix", permissionsCmd, cli.PermissionsMatrixOptions{}, cli.RunPermissionsMatrix).Short =
		"Print the declared permission capability matrix (settings × runtimes)"
	clicky.AddNamedCommandWithContext("explain", permissionsCmd, cli.PermissionsExplainOptions{}, cli.RunPermissionsExplain).Short =
		"Show what a prompt's permissions compile to on each runtime, and the portable form"
	clicky.AddNamedCommand("convert", permissionsCmd, cli.PermissionsConvertOptions{}, cli.RunPermissionsConvert).Short =
		"Rewrite a prompt or preset's permissions as permissions.access when the conversion is exact or tighter"

	sandboxCmd := &cobra.Command{
		Use:   "sandbox",
		Short: "Sandbox configuration tools",
	}
	sandboxCmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		fmt.Fprint(os.Stderr, cli.SandboxHelp().ANSI())
	})
	rootCmd.AddCommand(sandboxCmd)
	clicky.AddNamedCommand("generate", sandboxCmd, cli.SRTGenerateOptions{}, cli.RunSRTGenerate).Short = "Generate sandbox-runtime config"
	clicky.AddNamedCommand("presets", sandboxCmd, cli.SandboxPresetsOptions{}, cli.RunSandboxPresets).Short = "List available sandbox-runtime presets"

	credentialsCmd := &cobra.Command{
		Use:   "credentials",
		Short: "Mirror the host's agent CLI logins to sandbox destinations",
	}
	// Same reason git-agent sets its own: without this it inherits the parent's
	// help func, which prints the sandbox command list and makes this group
	// undiscoverable.
	credentialsCmd.SetHelpFunc(func(c *cobra.Command, _ []string) {
		fmt.Fprint(os.Stderr, c.UsageString())
	})
	sandboxCmd.AddCommand(credentialsCmd)
	// Local-only for the same reason as the git-agent subtree: `sync` reads this
	// host's keychain and writes a credential to a directory or a cluster, which
	// must not be reachable as unauthenticated REST under /api/v1.
	clicky.MarkLocalOnly(credentialsCmd)
	clicky.AddNamedCommandWithContext("status", credentialsCmd, cli.CredentialsOptions{}, cli.RunCredentialsStatus).Short = "Report each agent login's expiry and where it publishes"
	clicky.AddNamedCommandWithContext("sync", credentialsCmd, cli.CredentialsOptions{}, cli.RunCredentialsSync).Short = "Publish the redacted logins to their destinations once"

	gitAgentCmd := &cobra.Command{
		Use:   "git-agent",
		Short: "Enroll and serve remote git-agent sandboxes (SPEC-git-agent-protocol)",
	}
	// Without its own help func this inherits the parent's, which prints the
	// sandbox generate/presets help and makes this group undiscoverable.
	gitAgentCmd.SetHelpFunc(func(c *cobra.Command, _ []string) {
		if c == gitAgentCmd {
			fmt.Fprint(os.Stderr, cli.GitAgentHelp().ANSI())
			return
		}
		fmt.Fprint(os.Stderr, c.UsageString())
	})
	sandboxCmd.AddCommand(gitAgentCmd)
	// Every leaf here administers the host rather than serving a resource, and
	// RegisterExecutionRoutes publishes cobra commands as unauthenticated REST
	// under /api/v1. Cobra's Hidden flag does NOT exclude them — shouldConvertCommand
	// only honours this annotation — so without it `serve` blocks the server on an
	// SSH listener, `hook` runs hook sets against a caller-chosen repo, `run-task`
	// launches an agent in an arbitrary worktree, `ssh` exits the process, and `add`
	// mints a join token. IsLocalOnly walks parents, so this covers the subtree.
	clicky.MarkLocalOnly(gitAgentCmd)
	clicky.AddNamedCommandWithContext("add", gitAgentCmd, cli.GitAgentAddOptions{}, cli.RunGitAgentAdd).Short = "Enroll a new agent: mint a captain token and print the join command"
	clicky.AddNamedCommand("list", gitAgentCmd, cli.GitAgentListOptions{}, cli.RunGitAgentList).Short = "List enrolled agents and pending enrollments"
	clicky.AddNamedCommand("revoke", gitAgentCmd, cli.GitAgentRevokeOptions{}, cli.RunGitAgentRevoke).Short = "Revoke an enrolled agent's key"
	clicky.AddNamedCommandWithContext("deploy", gitAgentCmd, cli.GitAgentDeployOptions{}, cli.RunGitAgentDeploy).Short = "Enroll an agent and run its sidecar on docker or kubernetes"
	clicky.AddNamedCommandWithContext("undeploy", gitAgentCmd, cli.GitAgentUndeployOptions{}, cli.RunGitAgentUndeploy).Short = "Tear down a deployed sidecar and revoke its key"
	clicky.AddNamedCommandWithContext("serve", gitAgentCmd, cli.GitAgentServeOptions{}, cli.RunGitAgentServe).Short = "Run the receive endpoint on this host (agent sidecar or supervisor mailbox)"
	hookLeaf := clicky.AddNamedCommandWithContext("hook", gitAgentCmd, cli.GitAgentHookOptions{}, cli.RunGitAgentHook)
	hookLeaf.Short = "Internal: receive-hook entrypoint invoked by the installed shims"
	hookLeaf.Hidden = true
	runTaskLeaf := clicky.AddNamedCommandWithContext("run-task", gitAgentCmd, cli.GitAgentRunTaskOptions{}, cli.RunGitAgentRunTask)
	runTaskLeaf.Short = "Internal: work a dispatched task in its worktree, then commit and push"
	runTaskLeaf.Hidden = true
	gitAgentCmd.AddCommand(&cobra.Command{
		Use:                "ssh",
		Hidden:             true,
		Short:              "Internal: GIT_SSH_COMMAND transport for dispatch and relay pushes",
		DisableFlagParsing: true,
		RunE: func(_ *cobra.Command, args []string) error {
			os.Exit(gitagent.SSHClientMain(args))
			return nil
		},
	})

	for _, parent := range []*cobra.Command{sandboxCmd, rootCmd} {
		substrateCmd := &cobra.Command{
			Use:   "substrate",
			Short: "List, diagnose and configure substrate backends and sweep leftover environments",
		}
		// Its own help func, as git-agent's and credentials' have: the parent's prints the sandbox
		// command list.
		substrateCmd.SetHelpFunc(func(c *cobra.Command, _ []string) {
			fmt.Fprint(os.Stderr, c.UsageString())
		})
		parent.AddCommand(substrateCmd)
		// run-task runs a task from its directory and talks to its caller on stdout, and sweep deletes
		// environments; served as REST they would run an agent on a caller-chosen directory and delete
		// another user's environments.
		clicky.MarkLocalOnly(substrateCmd)
		clicky.AddNamedCommand("list", substrateCmd, cli.SubstrateListOptions{}, cli.RunSubstrateList).Short =
			"List substrate backends configured in ~/.captain.yaml without contacting their clusters"
		clicky.AddNamedCommandWithContext("doctor", substrateCmd, cli.SubstrateDoctorOptions{}, cli.RunSubstrateDoctor).Short =
			"Check credentials, provider models, usage limits, connectivity and actor template access"
		substrateRunTask := clicky.AddNamedCommandWithContext("run-task", substrateCmd, cli.SubstrateRunTaskOptions{}, cli.RunSubstrateRunTask)
		substrateRunTask.Short = "Internal: run a substrate run's task in its environment and relay it on stdout"
		substrateRunTask.Hidden = true
		clicky.AddNamedCommandWithContext("sweep", substrateCmd, cli.SubstrateSweepOptions{}, cli.RunSubstrateSweep).Short =
			"Delete the environments a substrate backend's runs left behind, older than its maxLifetime"
		cli.AddSubstrateConfigure(substrateCmd)
	}

	tokenCmd := &cobra.Command{
		Use:   "token",
		Short: "Mint, list and revoke the bearer tokens that reach this captain over the network",
	}
	tokenCmd.SetHelpFunc(func(c *cobra.Command, _ []string) {
		if c == tokenCmd {
			fmt.Fprint(os.Stderr, cli.TokenHelp().ANSI())
			return
		}
		fmt.Fprint(os.Stderr, c.UsageString())
	})
	rootCmd.AddCommand(tokenCmd)
	// Local-only, and this one matters more than most: published as REST under
	// /api/v1, `create` would let a caller who can already reach the API mint
	// itself a durable credential — the bootstrap hole these tokens close.
	clicky.MarkLocalOnly(tokenCmd)
	clicky.AddNamedCommandWithContext("create", tokenCmd, cli.TokenCreateOptions{}, cli.RunTokenCreate).Short = "Mint a token and reveal its secret once"
	clicky.AddNamedCommandWithContext("list", tokenCmd, cli.TokenListOptions{}, cli.RunTokenList).Short = "List tokens and what each can reach"
	clicky.AddNamedCommandWithContext("revoke", tokenCmd, cli.TokenRevokeOptions{}, cli.RunTokenRevoke).Short = "Refuse a token from now on"

	RegisterAIRuntimeCommands(rootCmd)

	whoamiCmd := clicky.AddNamedCommand("whoami", rootCmd, cli.WhoamiOptions{}, cli.RunWhoami)
	whoamiCmd.Short = "List agent adapters, auth methods, and available models"
	whoamiCmd.Long = "Show every AI agent adapter (API providers and CLI agents), how each is authenticated (Captain vault, API-key env var, or CLI login), whether its CLI binary is installed, and the models each provider exposes via a live API call. Disabled models are hidden by default; pass --disabled=true to include them. Pass --models=false to skip the network probes, --mode/--provider to inspect a single runtime, or --no-cache to bypass the persisted model and pricing caches and re-query both live."

	configureCmd := clicky.AddNamedCommandWithContext("configure", rootCmd, cli.ConfigureOptions{}, cli.RunConfigure)
	configureCmd.Use = "configure [provider]"
	configureCmd.Short = "Configure provider defaults or validate and save an API token"
	configureCmd.Long = "Run without a provider for the interactive ~/.captain.yaml wizard. Run `captain configure <provider>` to securely prompt for, validate, and save an API token in ~/.config/captain/vault, or pass --agent, --model, --effort, and --active to save provider-specific runtime defaults. Token flags and runtime-default flags cannot be combined. Automation may pass the hidden --token flag, but command-line arguments can be retained in shell history or process listings. Use --test to validate the effective token without saving."

	// Local-only for the same reason as the git-agent group: published as REST it
	// lets a request start a nested server inside the running one.
	serveCmd := cli.NewServeCommand(info.Version)
	clicky.MarkLocalOnly(serveCmd)
	rootCmd.AddCommand(serveCmd)

	attachmentsCmd := &cobra.Command{Use: "attachments", Short: "Manage durable prompt attachments"}
	rootCmd.AddCommand(attachmentsCmd)
	clicky.AddNamedCommand("gc", attachmentsCmd, cli.AttachmentsGCOptions{}, cli.RunAttachmentsGC).Short = "Remove old unreferenced attachments"

	hookCmd := &cobra.Command{Use: "hook", Short: "Claude Code hook commands"}
	rootCmd.AddCommand(hookCmd)
	bashCheckCmd := &cobra.Command{Use: "bash-check", Short: "Scan bash command for violations (PreToolUse hook)", RunE: func(cmd *cobra.Command, args []string) error {
		_, err := cli.RunBashCheck(cli.BashCheckOptions{})
		return err
	}}
	hookCmd.AddCommand(bashCheckCmd)
	clicky.AddNamedCommand("install", bashCheckCmd, cli.HookInstallOptions{}, cli.RunBashCheckInstall)

	monitorHookCmd := &cobra.Command{Use: "monitor", Short: "Session monitoring hooks (hooks-first session tracking)"}
	hookCmd.AddCommand(monitorHookCmd)
	monitorNotifyCmd := &cobra.Command{
		Use:   "notify",
		Short: "Forward one provider hook event to captain serve",
		Long: "Runs captain-hook's notify in-process for hook entries installed before captain-hook existed: Claude Code lifecycle hooks pipe their JSON payload " +
			"on stdin, codex notify appends its payload as the final argument. The event is POSTed to the " +
			"running captain serve instance ($CAPTAIN_SERVER_URL or http://localhost:9020) with a 1s timeout " +
			"and always exits 0 — when serve is unreachable the event is dropped and the daily recon reconciles it.",
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			provider, _ := cmd.Flags().GetString("provider")
			url, _ := cmd.Flags().GetString("url")
			return cli.RunHookMonitorNotify(cli.HookMonitorNotifyOptions{Provider: provider, URL: url}, args)
		},
	}
	monitorNotifyCmd.Flags().String("provider", "claude", "Hook payload provider: claude or codex")
	monitorNotifyCmd.Flags().String("url", "", "Captain serve base URL (default $CAPTAIN_SERVER_URL or http://localhost:9020)")
	monitorHookCmd.AddCommand(monitorNotifyCmd)
	monitorStatusLineCmd := &cobra.Command{
		Use:   "statusline",
		Short: "Capture Claude Code's session cost estimate and pass stdin through",
		Long:  "Internal status-line adapter: passes Claude's status-line payload through unchanged and gives local estimate delivery a 10ms best-effort deadline.",
		RunE: func(cmd *cobra.Command, _ []string) error {
			url, _ := cmd.Flags().GetString("url")
			return cli.RunHookMonitorStatusline(cli.HookMonitorStatuslineOptions{URL: url})
		},
	}
	monitorStatusLineCmd.Flags().String("url", "", "Captain serve base URL (default $CAPTAIN_SERVER_URL or http://localhost:9020)")
	monitorHookCmd.AddCommand(monitorStatusLineCmd)
	matrixCmd := clicky.AddNamedCommand("matrix", hookCmd, cli.HookMatrixOptions{}, cli.RunHookMatrix)
	matrixCmd.Short = "Print what captain-hook gives each agent: state, pull, wake, push and read receipts"
	installCmd := clicky.AddNamedCommand("install", hookCmd, cli.HookMonitorInstallOptions{}, cli.RunHookMonitorInstall)
	installCmd.Short = "Install captain-hook into ~/.claude/settings.json and ~/.codex/config.toml"
	uninstallCmd := clicky.AddNamedCommand("uninstall", hookCmd, cli.HookUninstallOptions{}, cli.RunHookUninstall)
	uninstallCmd.Short = "Remove captain-hook from ~/.claude/settings.json and ~/.codex/config.toml"
	statusCmd := clicky.AddNamedCommand("status", hookCmd, cli.HookStatusOptions{}, cli.RunHookStatus)
	statusCmd.Short = "Show what captain-hook is installed into, and where its hooks write: state files, inboxes and the serve URL"
	monitorInstallCmd := clicky.AddNamedCommand("install", monitorHookCmd, cli.HookMonitorInstallOptions{}, cli.RunHookMonitorInstall)
	monitorInstallCmd.Short = "Alias of `captain hook install`"
	monitorUninstallCmd := clicky.AddNamedCommand("uninstall", monitorHookCmd, cli.HookUninstallOptions{}, cli.RunHookUninstall)
	monitorUninstallCmd.Short = "Alias of `captain hook uninstall`"

	projectsCmd := &cobra.Command{Use: "projects", Short: "Manage Claude Code project sessions"}
	rootCmd.AddCommand(projectsCmd)
	clicky.AddNamedCommand("list", projectsCmd, cli.ProjectsListOptions{}, cli.RunProjectsList)
	clicky.AddNamedCommand("clean", projectsCmd, cli.ProjectsCleanOptions{}, cli.RunProjectsClean)

	containerCmd := &cobra.Command{
		Use:   "container",
		Short: "Container sandbox builder for Claude Code",
		RunE: func(cmd *cobra.Command, args []string) error {
			return cli.RunContainerTUI()
		},
	}
	containerCmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		fmt.Fprint(os.Stderr, cli.ContainerHelp().ANSI())
	})
	rootCmd.AddCommand(containerCmd)
	clicky.AddNamedCommand("list", containerCmd, cli.ContainerListOptions{}, cli.RunContainerList).Short = "List discovered components"
	clicky.AddNamedCommand("generate", containerCmd, cli.ContainerGenerateOptions{}, cli.RunContainerGenerate).Short = "Generate Dockerfile and sandbox config"
	clicky.AddNamedCommand("build", containerCmd, cli.ContainerBuildOptions{}, cli.RunContainerBuild).Short = "Build container image"
	clicky.AddNamedCommand("run", containerCmd, cli.ContainerRunOptions{}, cli.RunContainerRun).Short = "Run container sandbox"

	cli.RegisterPromptEntity()
	cli.RegisterRuntimeEntities()
	cli.RegisterBudgetEntities()
	clicky.GenerateCLI(rootCmd)
	if err := cli.AttachPromptListOutput(rootCmd); err != nil {
		fmt.Fprintf(os.Stderr, "failed to attach prompt list output: %v\n", err)
		os.Exit(1)
	}
	if err := cli.AttachPromptSchemaFlag(rootCmd); err != nil {
		fmt.Fprintf(os.Stderr, "failed to attach prompt schema flag: %v\n", err)
		os.Exit(1)
	}
	if err := cli.AttachPromptHelp(rootCmd); err != nil {
		fmt.Fprintf(os.Stderr, "failed to attach prompt help: %v\n", err)
		os.Exit(1)
	}
	if err := cli.AttachPromptInputFiles(rootCmd); err != nil {
		fmt.Fprintf(os.Stderr, "failed to attach prompt input files: %v\n", err)
		os.Exit(1)
	}
	if err := cli.AttachPromptUI(rootCmd, info.Version); err != nil {
		fmt.Fprintf(os.Stderr, "failed to attach prompt ui: %v\n", err)
		os.Exit(1)
	}

	mcpConfig := &mcp.Config{
		Name:    "captain",
		Version: info.Version,
		Tools: mcp.ToolsConfig{
			AutoExpose: true,
			Exclude: []string{
				"^sandbox",
				"^substrate",
				"^projects",
				"^container",
				"^hook",
				"^ai",
				"^verify",
			},
		},
	}
	mcpCmd := mcp.NewCommandWithConfig(mcpConfig)
	// Clear the -v shorthand only if the mcp command registers a verbose flag;
	// newer clicky versions don't, and an unconditional Lookup(...).Shorthand
	// dereferences nil.
	if vf := mcpCmd.PersistentFlags().Lookup("verbose"); vf != nil {
		vf.Shorthand = ""
	}
	rootCmd.AddCommand(mcpCmd)

	cmuxCmd := &cobra.Command{Use: "cmux", Short: "Cmux terminal multiplexer commands"}
	rootCmd.AddCommand(cmuxCmd)
	cmuxInfoCmd := clicky.AddNamedCommandWithContext("info", cmuxCmd, cli.CmuxInfoOptions{}, cli.RunCmuxInfo)
	cmuxInfoCmd.Use = "info [copy-id-lines|pid]..."
	cmuxInfoCmd.Short = "Inspect processes running in a cmux target"
	cmuxInfoCmd.Long = "Resolve copied cmux workspace, pane, or surface IDs (or a PID) and report each process, runtime, CPU, memory, and listening TCP ports. Use --stack to request Go goroutine stacks through gops."
	screenshotCmd := clicky.AddNamedCommand("screenshot", cmuxCmd, cli.CmuxScreenshotOptions{}, cli.RunCmuxScreenshot)
	screenshotCmd.Short = "Take a screenshot of the active browser surface"
	screenshotCmd.Long = "Capture a screenshot of the currently focused browser panel in cmux and copy the file path to the clipboard."

	portCmd := &cobra.Command{Use: "port", Short: "Port management commands"}
	rootCmd.AddCommand(portCmd)
	portKillCmd := clicky.AddNamedCommandWithContext("kill", portCmd, cli.PortKillOptions{}, cli.RunPortKill)
	portKillCmd.Short = "Kill the process listening on a TCP port"
	portKillCmd.Long = "Find the process bound to the specified TCP port and kill it with SIGKILL. Reports the process name and PID before killing."

	extensions.CobraExtensions(rootCmd).Interactive()
	return rootCmd
}

// bindHistoryAtRoot binds HistoryOptions directly to the root cobra command,
// so `captain` behaves exactly like `captain history` (same flags, same RunE).
// This mirrors clicky.AddNamedCommand but skips creating a child command.
func bindHistoryAtRoot(cmd *cobra.Command) {
	optsType := reflect.TypeFor[cli.HistoryOptions]()
	fieldInfos, err := flags.ParseStructFields(optsType)
	if err != nil {
		panic(fmt.Sprintf("failed to parse HistoryOptions fields: %v", err))
	}

	flagValues := make(map[string]*flags.FlagValue)
	var argsField *flags.FlagValue
	for _, info := range fieldInfos {
		fv := flags.BindFlag(cmd, info)
		if fv == nil {
			continue
		}
		key := info.FlagName
		if key == "" && info.IsArgs {
			key = flags.ARGS
		}
		flagValues[key] = fv
		if info.IsArgs {
			argsField = fv
		}
	}

	if argsField != nil {
		cmd.Args = cobra.MinimumNArgs(0)
	}

	cmd.RunE = func(c *cobra.Command, args []string) error {
		optsValue := reflect.New(optsType).Elem()
		for _, fv := range flagValues {
			argsToPass := []string(nil)
			if fv.IsArgs {
				argsToPass = args
			}
			if err := flags.AssignFieldValue(optsValue, fv, argsToPass, isStdinAvailable()); err != nil {
				return err
			}
		}

		opts := optsValue.Interface().(cli.HistoryOptions)
		if filter := cli.HistoryTextFilterFromGlobal(clicky.Flags.Filter); filter != "" {
			opts.TextFilter = filter
			clicky.Flags.Filter = ""
		}
		result, err := cli.RunHistory(opts)
		if err != nil {
			return err
		}
		if err := clicky.Flags.ParseFormatSpec(); err != nil {
			return err
		}
		return clicky.PrintAndWriteSinks(result, clicky.Flags.FormatOptions)
	}
}

func isStdinAvailable() bool {
	stat, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (stat.Mode() & os.ModeCharDevice) == 0
}
