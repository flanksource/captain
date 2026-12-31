package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/budgets"
	"github.com/flanksource/captain/pkg/captaintoken"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/gitagent"
	"github.com/flanksource/captain/pkg/monitor"
	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/flanksource/clicky/route"
	"github.com/flanksource/clicky/rpc"
	rpchttp "github.com/flanksource/clicky/rpc/http"
	"github.com/flanksource/clicky/task"
	"github.com/spf13/cobra"
)

type ServeOptions struct {
	Host       string
	Port       int
	Dev        bool
	UIPort     int
	Open       bool
	PromptDirs []string
	MCPServers []aichat.MCPServer
	// TLS serves HTTPS, generating and reusing a self-signed certificate
	// beside the git-agent keys. It is off by default because the ordinary
	// case is a loopback UI, and turning every local URL into https would
	// mean a certificate warning for no gain.
	TLS bool
	// TLSCert and TLSKey supply a real certificate instead of the generated
	// one. Both or neither.
	TLSCert string
	TLSKey  string
	// TLSHosts are the addresses agents will reach this server on. They are
	// added to a generated certificate's subject names, and checked against a
	// supplied one — a certificate that omits the address agents dial fails at
	// the client, and by then every agent is already enrolled against it.
	TLSHosts []string
	// promptUI is set on a server `prompt run --ui` starts for its page.
	promptUI *promptUIServer
}

func NewServeCommand(version string) *cobra.Command {
	opts := ServeOptions{
		Host:   "localhost",
		Port:   9020,
		UIPort: 0,
	}

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the Captain agent launcher UI",
		Long: `Start Captain's HTTP API and web UI.

The API exposes Clicky RPC endpoints at /api/openapi.json and /api/v1/..., plus
the AI chat backend at /api/chat. The UI launches the existing "captain ai agent"
operation and opens follow-up chat windows that resume the returned agent
session.

With --dev, Captain also starts the Vite dev server from pkg/cli/webapp and
proxies /api back to this Go process.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := opts.validate(); err != nil {
				return err
			}
			return RunServe(cmd.Context(), cmd.Root(), opts, version, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}

	cmd.Flags().StringVar(&opts.Host, "host", opts.Host, "Host to bind the API server to")
	cmd.Flags().IntVarP(&opts.Port, "port", "p", opts.Port, "Port to bind the API server to")
	cmd.Flags().BoolVar(&opts.Dev, "dev", false, "Launch the Vite dev server with /api proxied to Captain")
	cmd.Flags().IntVar(&opts.UIPort, "ui-port", opts.UIPort, "Port for the Vite dev server when --dev is set (random by default)")
	cmd.Flags().BoolVar(&opts.Open, "open", false, "Open the web UI in the default browser")
	cmd.Flags().StringArrayVar(&opts.PromptDirs, "prompt-dir", nil, "Additional local directory containing .prompt files (repeatable)")
	cmd.Flags().BoolVar(&opts.TLS, "tls", false, "Serve HTTPS, generating and reusing a self-signed certificate beside the git-agent keys")
	cmd.Flags().StringVar(&opts.TLSCert, "tls-cert", "", "PEM certificate to serve instead of the generated one")
	cmd.Flags().StringVar(&opts.TLSKey, "tls-key", "", "PEM private key for --tls-cert")
	cmd.Flags().StringArrayVar(&opts.TLSHosts, "tls-host", nil, "Address agents will reach this server on; added to the certificate (repeatable)")

	return cmd
}

func RunServe(ctx context.Context, rootCmd *cobra.Command, opts ServeOptions, version string, stdout, stderr io.Writer) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	db, err := captainServeDB(ctx)
	if err != nil {
		return err
	}
	threadStore, err := aichat.NewDatabaseThreadStore(db)
	if err != nil {
		return err
	}
	fixedBudgetDB := func(context.Context) (*database.DB, error) { return db, nil }
	budgetCatalog, err := budgets.NewCatalog(budgets.CatalogOptions{Read: fixedBudgetDB})
	if err != nil {
		return err
	}
	authority, err := aichat.NewDatabaseExecutionAuthority(db, aichat.WithBudgetCatalog(budgetCatalog))
	if err != nil {
		return err
	}
	attachmentStore, err := newAttachmentStore(cwd)
	if err != nil {
		return err
	}
	listener, addr, servePort, err := listenCaptainServer(opts.Host, opts.Port)
	if err != nil {
		return err
	}
	defer listener.Close()
	// Resolved once, before anything is registered: the certificate decides both
	// what this server presents and what a joining agent is told to pin, and
	// resolving it twice could hand out one that is not the one being served.
	certificate, err := serveCertificate(opts)
	if err != nil {
		return err
	}
	openAPIConfig := &rpc.OpenAPIConfig{
		Title:       "Captain",
		Description: "Captain command and agent launcher API.",
		Version:     version,
	}
	serveConfig := &rpc.ServeConfig{
		Include: func(op *rpc.RPCOperation) bool {
			switch op.Name {
			case "sessions list", "sessions get", "sessions live", "sessions answer", "sessions deliver", "sessions tokens", "sessions requests", "ai prompt", "ai models":
				return false
			case "whoami":
				op.Method = http.MethodGet
			}
			return true
		},
		Host:        opts.Host,
		Port:        servePort,
		Title:       openAPIConfig.Title,
		Description: openAPIConfig.Description,
		Version:     openAPIConfig.Version,
		Executor: &rpc.ExecutorConfig{
			Enabled:    true,
			SkipPreRun: true,
			PathPrefix: "/api/v1",
		},
	}

	rpcServer := rpc.NewSwaggerServer(serveConfig, rootCmd, openAPIConfig)
	openAPISpec, err := rpc.NewOpenAPIGenerator(openAPIConfig).GenerateFromCobraWithConfig(rootCmd, rpcServer.ConverterConfig())
	if err != nil {
		return err
	}
	addCaptainPromptRunPaths(openAPISpec)
	for path, operations := range ProviderConfigurationPaths() {
		openAPISpec.Paths[path] = operations
	}
	addCaptainDisabledPaths(openAPISpec)
	addCaptainAdapterSchemaPaths(openAPISpec)
	addCaptainSessionTokenPaths(openAPISpec)
	chat, mcpTools, err := newCaptainChatService(ctx, rootCmd, opts, cwd, authority, attachmentStore)
	if err != nil {
		return err
	}
	defer func() {
		if err := mcpTools.Close(); err != nil {
			log.Errorf("close Captain MCP tools: %v", err)
		}
	}()

	// Prompt runs are tracked as clicky task groups. Disable terminal rendering:
	// serve runs on a TTY, so otherwise the task manager draws progress bars over
	// the server log. Concurrency is the global manager's worker pool (4), which
	// is plenty for parallel prompt runs.
	task.SetNoRender(true)

	mux := http.NewServeMux()
	router := route.NewRouter(mux)
	mux.Handle("GET /api/openapi.json", handleCaptainOpenAPI(openAPISpec, false))
	mux.Handle("GET /api/openapi.yaml", handleCaptainOpenAPI(openAPISpec, true))
	mux.HandleFunc("GET /health", rpcServer.HandleHealth)
	rpcServer.RegisterExecutionRoutes(router)
	mux.HandleFunc("POST /api/captain/chat/threads/from-agent", handleThreadFromAgent(threadStore))
	mux.HandleFunc("GET /api/captain/contexts", handleContexts())
	mux.HandleFunc("GET /api/captain/projects", handleProjects())
	mux.HandleFunc("GET /api/v1/sessions", sessionListHandler(RunSessionList))
	mux.HandleFunc("GET /api/v1/sessions/changes", handleSessionChanges)
	mux.HandleFunc("GET /api/v1/sessions/throughput", handleSessionsThroughput())
	if err := registerSessionCacheRoutes(router, "/api/captain/cache"); err != nil {
		return err
	}
	mux.HandleFunc("POST /api/captain/hooks/{provider}", handleMonitorHookEvent())
	mux.Handle("GET /api/captain/ai/permissions/catalog", PermissionCatalogHandler(cwd))
	mux.HandleFunc("GET /api/v1/prompt/schema", handlePromptSchema())
	registerAdapterSchemaHandlers(mux)
	registerSandboxHandlers(mux)
	RegisterProviderConfiguration(mux)
	registerDisabledHandlers(mux)
	mux.HandleFunc("GET /api/captain/secrets/resources", handleSecretResources())
	mux.HandleFunc("GET /api/captain/secrets/preview", handleSecretPreview())
	mux.HandleFunc("POST /api/attachments", handleAttachmentUpload(attachmentStore))
	mux.HandleFunc("GET /api/attachments/{id}", handleAttachmentGet(attachmentStore))
	// Task tracking: /api/captain/tasks, /tasks/stream, /tasks/{id}, and the
	// /tasks/runs/stream run-list SSE the clicky-ui useTaskRuns hook subscribes to.
	// /tasks/stream multiplexes the live entries of the captain sessions its
	// tasks name, read from the same database SessionHandler reads them from.
	task.RegisterSessionSource(captainSessionType, captainSessionSource{open: captainDB})
	task.RegisterHandlers(route.NewRouter(mux), "/api/captain")
	mux.HandleFunc("GET /api/captain/prompt/ui", handlePromptUISeed(opts.promptUI, cwd))
	mux.HandleFunc("POST /api/captain/prompt/ui/defaults", handlePromptUIDefaults(cwd))
	// Live session history and controls for a prompt run.
	mux.Handle("/api/captain/prompt/runs/", http.StripPrefix("/api/captain/prompt/runs", PromptRunHandler()))
	transcriptOptions, transcriptStore, err := OpenSessionTranscript()
	if err != nil {
		return err
	}
	if transcriptStore != nil {
		defer func() {
			if err := transcriptStore.Close(); err != nil {
				log.Warnf("close session transcript store: %v", err)
			}
		}()
	}
	mux.Handle(captainSessionsMount+"/", http.StripPrefix(captainSessionsMount, sessionTranscriptMiddleware(SessionHandler(), transcriptOptions)))
	chat.RegisterChat(mux)

	// The supervisor's git-agent mailbox, hosted here rather than in its own
	// process: this is the process that holds the database the tokens live in.
	if err := registerGitHandlers(mux, db, addr, certificate); err != nil {
		return err
	}

	uiHandler, err := startCaptainUI(ctx, opts, servePort, stderr)
	if err != nil {
		return err
	}
	// Keep API matching separate so unknown paths and method mismatches cannot
	// fall through to the SPA's client-side routing fallback.
	root := http.NewServeMux()
	root.Handle("/api/", mux)
	chat.RegisterSessions(root, mux)
	root.Handle("/health", mux)
	root.Handle(gitagent.GitHTTPPrefix, mux)
	root.Handle("/", uiHandler)

	tlsConfig := serveTLSConfig(certificate)
	scheme := "http"
	if tlsConfig != nil {
		scheme = "https"
	}
	// Export the serve URL so every captain-launched agent (and the hook
	// receiver subprocesses its sessions spawn) delivers hook events to this
	// instance even off the default port.
	if err := os.Setenv(hook.ServeURLEnv, scheme+"://"+addr); err != nil {
		return err
	}
	// Auth sits outside the database-context middleware so an unauthenticated
	// request is refused before it can resolve a context or open a pool.
	auth := TokenAuthMiddleware(TokenAuthConfig{
		Verifier: captaintoken.NewVerifier(db.LookupAPIToken),
		Touch:    db.TouchAPIToken,
	})
	// Built before the handler so every request carries it, including the
	// RPC-executed commands, which run in the request's context.
	sessionCache, err := NewSessionCache(ctx, db)
	if err != nil {
		return err
	}
	defer RunSessionCache(ctx, sessionCache)()
	httpSrv := &http.Server{
		Addr: addr,
		Handler: rpchttp.TimingMiddleware(
			auth(DatabaseContextMiddleware(monitoredSessionCacheMiddleware(sessionCache)(
				PromptSourcesMiddleware(opts.promptUI.middleware(root), PromptSources{Dirs: opts.PromptDirs}))))),
		TLSConfig: tlsConfig,
		// Bounded at the headers rather than the whole request: a synchronous
		// relay runs the supervisor's hook set inside the push, and a prompt
		// hook can take minutes. A 30s whole-request deadline would kill it
		// mid-verdict and report it to the agent as a broken connection.
		ReadHeaderTimeout: 30 * time.Second,
		// /api/chat streams SSE; a fixed write timeout truncates long turns.
		IdleTimeout: 60 * time.Second,
	}

	mon, err := monitor.New(monitor.Config{DB: db, HostID: captainHostID()})
	if err != nil {
		return err
	}
	setServeMonitor(mon)
	go func() {
		if err := mon.Run(ctx); err != nil {
			log.Errorf("session monitor stopped: %v", err)
		}
	}()
	select {
	case <-mon.Ready():
	case <-ctx.Done():
		return ctx.Err()
	}
	liveSessions, err := db.CountLiveRootSessions(ctx)
	if err != nil {
		return err
	}
	dsn, source := contextDatabaseIdentity(defaultDatabaseContextName)
	log.Infof("Database Info: source=%q dsn=%q live_sessions=%d", source, database.MaskDSN(dsn), liveSessions)
	if contexts, err := databaseContexts(); err != nil {
		// Reads can select a context per request, so a malformed context
		// configuration is a startup error rather than a surprise mid-session.
		return err
	} else if len(contexts) > 1 {
		log.Infof("Read-only database contexts: %s", strings.Join(databaseContextNames(contexts[1:]), ", "))
	}

	stopSessionHost := StartSessionHost(ctx)
	defer stopSessionHost()

	// A prompt UI is one command's page beside whichever server publishes.
	if opts.promptUI == nil {
		if err := startCredentialPublisher(ctx, stdout); err != nil {
			return err
		}
	}

	errCh := make(chan error, 1)
	go func() {
		fmt.Fprintf(stdout, "Captain API listening on %s://%s\n", scheme, addr)
		fmt.Fprintf(stdout, "  UI:           %s://%s/\n", scheme, addr)
		fmt.Fprintf(stdout, "  OpenAPI JSON: %s://%s/api/openapi.json\n", scheme, addr)
		fmt.Fprintf(stdout, "  AI Chat:      %s://%s/api/chat\n", scheme, addr)
		fmt.Fprintf(stdout, "  git-agent:    %s://%s%s\n", scheme, addr, gitagent.GitHTTPPrefix)
		// ServeTLS with an already-configured TLSConfig: the certificate comes
		// from serveTLSConfig, which reuses one rather than issuing per start.
		serve := httpSrv.Serve
		if tlsConfig != nil {
			serve = func(l net.Listener) error { return httpSrv.ServeTLS(l, "", "") }
		}
		if err := serve(listener); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	openURL := fmt.Sprintf("%s://%s/", scheme, addr)
	if opts.promptUI != nil {
		openURL = fmt.Sprintf("%s://%s%s", scheme, addr, promptUIPath)
		opts.promptUI.listening(openURL)
	}
	if opts.Open {
		go func() {
			time.Sleep(500 * time.Millisecond)
			if err := rpc.OpenBrowser(openURL); err != nil {
				fmt.Fprintf(stderr, "failed to open browser: %v\n", err)
			}
		}()
	}

	select {
	case <-ctx.Done():
		StopPromptRuns(promptRunSettleTimeout)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return httpSrv.Shutdown(shutdownCtx)
	case err := <-errCh:
		return err
	}
}

func writeServeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
