package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/flanksource/captain/internal/snapshots"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/load"
	sessionquery "github.com/flanksource/captain/pkg/session/query"
	sessioncache "github.com/flanksource/captain/pkg/session/query/cache"
	sessiontranscript "github.com/flanksource/captain/pkg/session/transcript"
	"github.com/flanksource/clicky"
	clickyapi "github.com/flanksource/clicky/api"
	"github.com/flanksource/clicky/cache/swr"
	rpchttp "github.com/flanksource/clicky/rpc/http"
	"github.com/flanksource/commons/logger"
	"github.com/google/uuid"
)

type SessionGetResult struct {
	RootSessionID string           `json:"rootSessionId,omitempty"`
	Sessions      []SessionGetItem `json:"sessions"`
	Total         int              `json:"total"`
}

type SessionGetItem struct {
	CaptainID         string `json:"captainId"`
	ParentSessionID   string `json:"parentSessionId,omitempty"`
	RootSessionID     string `json:"rootSessionId,omitempty"`
	ProviderSessionID string `json:"providerSessionId,omitempty"`
	Host              string `json:"host,omitempty"`
	Aggregate         bool   `json:"aggregate,omitempty"`
	DetailAvailable   bool   `json:"detailAvailable"`
	// DetailSource names the source of each facet of Detail. DetailAvailable
	// alone could not tell a parsed transcript from a single synthesised prompt
	// message, which is how an un-ingested session read as an empty one.
	DetailSource map[string]string `json:"detailSource,omitempty"`
	Summary      SessionRecord     `json:"summary"`
	Detail       *session.Session  `json:"detail,omitempty"`
	// Browsers are the live agent-browser sessions this agent session launched.
	Browsers    []BrowserSession  `json:"browsers,omitempty"`
	ActiveRunID string            `json:"activeRunId,omitempty"`
	Chat        *ChatCapabilities `json:"chat,omitempty"`
	ChatState   *ChatStateFrame   `json:"chatState,omitempty"`
	// PermissionModes are the postures a continued session may start with;
	// absent when the session cannot be resumed.
	PermissionModes []api.PermissionMode `json:"permissionModes,omitempty"`
	// Execution is the transcript row a launcher-owned session ran in. It is set
	// when the provider's log landed on a separate row; the session keeps its own
	// identity while its usage, working directory and resume target come from here.
	Execution *SessionExecution `json:"execution,omitempty"`
	notice    transcriptNotice
}

// SessionExecution names the provider transcript row a session executed in.
type SessionExecution struct {
	CaptainID string `json:"captainId"`
	Source    string `json:"source"`
	CWD       string `json:"cwd,omitempty"`
	Model     string `json:"model,omitempty"`
}

type sessionGetStore interface {
	sessionOverviewStore
	sessionquery.Store
	sessionquery.TranscriptStore
	sessionquery.TranscriptChildStore
}

// RunSessionGet returns every Captain session matching an exact Captain UUID
// or provider-session-id prefix. Transcript-less matches remain visible via
// their overview metadata; recorded transcripts and native prompt runs are
// projected into the same detail model and paged.
func RunSessionGet(ctx context.Context, opts SessionGetOptions) (SessionGetResult, error) {
	if strings.TrimSpace(opts.ID) == "" {
		return SessionGetResult{}, fmt.Errorf("id is required")
	}
	db, err := trackedSessionDB(ctx, captainDB)
	if err != nil {
		return SessionGetResult{}, err
	}
	if opts.Follow {
		// The transcript is printed as it streams, so nothing is left to render.
		return SessionGetResult{}, followSessionGet(ctx, db, opts, os.Stdout)
	}
	if opts.Limit == 0 && opts.Tail == 0 && opts.Before == "" {
		return runSessionExport(ctx, db, opts)
	}
	return runSessionGet(ctx, db, opts)
}

func runSessionExport(ctx context.Context, db *database.DB, opts SessionGetOptions) (result SessionGetResult, err error) {
	if !sessionquery.UsesConfiguredTranscript(ctx) && activeDatabaseContextName(ctx) == defaultDatabaseContextName {
		options, store, openErr := OpenSessionTranscript()
		if openErr != nil {
			return SessionGetResult{}, openErr
		}
		if store != nil {
			defer func() { err = errors.Join(err, store.Close()) }()
		}
		if options != nil && options.Source != nil {
			ctx = sessionquery.WithTranscriptOptions(ctx, options)
		}
	}
	opts.readPage = sessionquery.UsesConfiguredTranscript(ctx)
	return runSessionGet(ctx, db, opts)
}

// trackedSessionDB opens a session's database, timed as the request's database phase.
func trackedSessionDB(ctx context.Context, open sessionDB) (*database.DB, error) {
	stopDatabase := rpchttp.Track(ctx, "database")
	defer stopDatabase()
	return open(ctx)
}

func runSessionGet(ctx context.Context, db sessionGetStore, opts SessionGetOptions) (SessionGetResult, error) {
	id := strings.TrimSpace(opts.ID)
	if id == "" {
		return SessionGetResult{}, fmt.Errorf("id is required")
	}
	stopLookup := rpchttp.Track(ctx, "lookup")
	sessions, err := sessionquery.ResolveFolded(ctx, db, id)
	stopLookup()
	if err != nil {
		return SessionGetResult{}, err
	}
	if cache := SessionCacheFromContext(ctx); cache != nil && !opts.resumeOnly {
		primary, resolveErr := primaryFoldedSession(id, sessions)
		if resolveErr == nil {
			root := primary.Session.ID
			if primary.Session.RootSessionID != nil {
				root = *primary.Session.RootSessionID
			}
			if err := cache.Touch(ctx, root); err != nil {
				return SessionGetResult{}, err
			}
		}
	}
	if opts.Primary {
		primary, err := primaryFoldedSession(id, sessions)
		if err != nil {
			return SessionGetResult{}, err
		}
		stopHydrate := rpchttp.Track(ctx, "hydrate")
		item, err := buildSessionGetItem(ctx, db, primary, opts)
		stopHydrate()
		if err != nil {
			return SessionGetResult{}, err
		}
		return SessionGetResult{Sessions: []SessionGetItem{item}, Total: 1}, nil
	}

	items := make([]SessionGetItem, 0, len(sessions))
	for i := range sessions {
		stopHydrate := rpchttp.Track(ctx, "hydrate")
		item, itemErr := buildSessionGetItem(ctx, db, sessions[i], opts)
		stopHydrate()
		if itemErr != nil {
			return SessionGetResult{}, itemErr
		}
		items = append(items, item)
	}
	if !opts.readPage {
		stopBrowsers := rpchttp.Track(ctx, "browsers")
		attachBrowserSessions(ctx, items)
		stopBrowsers()
	}

	rootID := ""
	if len(items) > 1 && items[0].ParentSessionID == "" {
		rootID = items[0].CaptainID
	}
	return SessionGetResult{RootSessionID: rootID, Sessions: items, Total: len(items)}, nil
}

// primaryFoldedSession is the session an identity names: the only match, or
// the root of the thread a root id expanded to (listed first, with no parent).
func primaryFoldedSession(id string, sessions []sessionquery.FoldedOverview) (sessionquery.FoldedOverview, error) {
	switch {
	case len(sessions) == 0:
		return sessionquery.FoldedOverview{}, fmt.Errorf("%w: session %s not found", database.ErrSessionNotFound, id)
	case len(sessions) == 1:
		return sessions[0], nil
	}
	root := sessions[0].Session
	if parsed, err := uuid.Parse(id); err == nil && root.ID == parsed && root.ParentSessionID == nil && root.RootSessionID == nil {
		return sessions[0], nil
	}
	return sessionquery.FoldedOverview{}, fmt.Errorf("%w: session id %s is ambiguous: it names %d unrelated sessions",
		database.ErrSessionConflict, id, len(sessions))
}

func buildSessionGetItem(ctx context.Context, db sessionGetStore, folded sessionquery.FoldedOverview, opts SessionGetOptions) (SessionGetItem, error) {
	overview := folded.Session
	item := SessionGetItem{
		CaptainID: overview.ID.String(), ProviderSessionID: stringOr(overview.ProviderSessionID, ""),
		Host: overview.HostID, Aggregate: stringOr(overview.AgentType, "") == "batch",
		Summary: recordFromOverview(overview),
	}
	if overview.ParentSessionID != nil {
		item.ParentSessionID = overview.ParentSessionID.String()
	}
	if overview.RootSessionID != nil {
		item.RootSessionID = overview.RootSessionID.String()
	}
	if folded.Transcript != nil {
		applyExecution(&item, *folded.Transcript)
	}
	capabilities := sessionChatCapabilities(item)
	item.Chat = &capabilities
	if capabilities.Resume {
		item.PermissionModes = resumePermissionModes(resumeTargetOf(item).Source)
	}
	chatRunning := false
	if active, ok := activeSessionChat(item); ok {
		var activeCapabilities ChatCapabilities
		item.ActiveRunID, activeCapabilities, item.ChatState = active.projection()
		item.Chat = &activeCapabilities
		chatRunning = !active.terminalState()
	}
	view, err := sessionView(ctx, db, folded, opts.readPage)
	if err != nil {
		return SessionGetItem{}, err
	}
	detail := view.Detail
	if err := applyLaunchPermissionMode(detail); err != nil {
		return SessionGetItem{}, fmt.Errorf("session %s: %w", overview.ID, err)
	}
	if opts.resumeOnly {
		item.Detail = detail
		return item, nil
	}
	item.DetailSource = view.Facets
	enrichSessionDetail(detail, item.Summary)
	hookStore, err := sessionDeliverer.StateStore()
	if err != nil {
		return SessionGetItem{}, err
	}
	if detail.ProviderSessionID == "" {
		detail.ProviderSessionID = item.ProviderSessionID
	}
	detail.Title = item.Summary.Title
	if cache := SessionCacheFromContext(ctx); cache != nil {
		row, err := cache.Row(ctx, overview.ID)
		if err == nil {
			detail.Title = *row.Title
		} else if !errors.Is(err, sessioncache.ErrNotFound) {
			return SessionGetItem{}, err
		}
	} else if session.DecodeMetadata(overview.Metadata).TitleSource != string(database.SessionTitleUser) {
		if err := detail.RefreshCodexTitle(); err != nil {
			return SessionGetItem{}, fmt.Errorf("session %s: %w", overview.ID, err)
		}
	}
	item.Summary.Title = detail.Title
	if err := mergeHookState(detail, hookStore); err != nil {
		return SessionGetItem{}, err
	}
	foldDetailUsage(&item.Summary, detail)
	item.DetailAvailable = facetSupplied(view.Facets, load.FacetMessages) || facetSupplied(view.Facets, load.FacetPrompt)
	item.Summary.DetailAvailable = item.DetailAvailable
	item.Summary.Messages = max(item.Summary.Messages, len(detail.Messages))
	item.Summary.Provider = firstNonEmpty(item.Summary.Provider, detail.Provider)
	item.Summary.ModelMode = firstNonEmpty(item.Summary.ModelMode, string(detail.ModelMode))
	item.Summary.Model = firstNonEmpty(item.Summary.Model, detail.Model)
	item.Summary.ReasoningEffort = firstNonEmpty(item.Summary.ReasoningEffort, detail.ReasoningEffort)
	var notice transcriptNotice
	if opts.readPage {
		page := opts
		full := opts.Limit == 0 && opts.Tail == 0 && opts.Before == ""
		if full {
			page.Offset = 0
		}
		err = fillSessionReadPage(ctx, db, folded, view, page)
		if sessionquery.UsesConfiguredTranscript(ctx) && len(detail.Messages) > 0 {
			item.DetailSource[string(load.FacetMessages)] = "recordstore"
			item.DetailAvailable = true
			item.Summary.DetailAvailable = true
			item.Summary.Messages = transcriptMessageCount(detail)
		}
		if err == nil && full {
			notice, err = applyTranscriptWindow(detail, opts, len(detail.Messages))
		}
	} else {
		notice, err = applyTranscriptWindow(detail, opts, item.Summary.Messages)
	}
	if err != nil {
		return SessionGetItem{}, fmt.Errorf("filter Captain session %s transcript: %w", overview.ID, err)
	}
	if chatRunning || (item.Summary.Live != nil && item.Summary.Live.Active) {
		detail.AwaitingInput = nil
	}
	item.notice = notice
	item.Detail = detail
	return item, nil
}

// composeSessionDetail composes one session aggregate from every source that holds
// facts about it.
//
// It used to be three mutually exclusive producers chosen by incidental database
// state — stored messages, then a recorded transcript path, then a prompt run —
// so which facts a caller received depended on which branch ran, and nothing in
// the response said which one did. Approvals were read in only one of the three,
// which is why a run suspended on a tool approval reported none at all.
//
// Every contributor now runs; load.Precedence decides contested facets. A source
// that fails is reported but does not fail the read: a transcript that will not
// parse must not hide the approval that is blocking the run.
func composeSessionDetail(ctx context.Context, db sessionGetStore, overview database.SessionOverview, execution *database.SessionOverview, metadataOnly bool) (*session.Session, load.Provenance, error) {
	stored, err := storedSource(ctx, db, overview, metadataOnly)
	if err != nil {
		return nil, load.Provenance{}, err
	}
	// A launcher row stores nothing of the conversation; the monitor ingested it
	// onto the transcript row, which is the only copy when the log is unreadable.
	if stored == nil && execution != nil {
		if stored, err = storedSource(ctx, db, *execution, metadataOnly); err != nil {
			return nil, load.Provenance{}, err
		}
	}

	stopCompose := rpchttp.Track(ctx, "compose")
	transcript, err := parsedTranscript(ctx, db, overview, execution)
	if err != nil {
		stopCompose()
		return nil, load.Provenance{}, err
	}
	if metadataOnly && transcript != nil {
		transcript.Messages = nil
		transcript.Events = nil
		transcript.Turns = session.TurnSummaries(transcript.Turns)
	}
	result, _, err := sessionquery.ComposeSession(ctx, db, overview, sessionquery.ComposeOptions{
		Stored: stored, Transcript: transcript,
	})
	stopCompose()
	if err != nil {
		return nil, load.Provenance{}, err
	}
	return result.Session, result.Provenance, nil
}

// parsedTranscript parses the transcript of the row that actually holds one.
// For a launcher-owned session that is its execution row — the transcript child
// the provider's log was ingested into — rather than the session asked for.
//
// A transcript that cannot be resolved or parsed is not an error — it is the
// normal state of a run whose log has not been ingested yet — so this reports
// nothing and lets the other sources answer.
func parsedTranscript(
	ctx context.Context,
	db sessionGetStore,
	overview database.SessionOverview,
	execution *database.SessionOverview,
) (*session.Session, error) {
	candidate, ok, err := transcriptCandidateFor(ctx, db, overview, execution)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	info, err := os.Stat(candidate.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect transcript %s: %w", overview.ID, err)
	}
	policy := snapshots.Transcript
	if database.SessionLifecycleStatus(overview.LifecycleStatus).Terminal() {
		policy = snapshots.Terminal
	}
	key := fmt.Sprintf("%p/%s/%d/%s/%q/%d/%d", db, overview.ID, overview.StateVersion, overview.LifecycleStatus, candidate, info.Size(), info.ModTime().UnixNano())
	parsed, err := swr.LoadLocal(ctx, snapshots.Pool, policy, key, func(ctx context.Context) (*session.Session, error) {
		stopParse := rpchttp.Track(ctx, "parse")
		defer stopParse()
		return sessiontranscript.Parse(candidate)
	})
	if err != nil {
		logger.Debugf("captain session %s: no usable transcript: %v", overview.ID, err)
		return nil, nil
	}
	parsed.ID = overview.ID.String()
	parsed.ProviderSessionID = stringOr(overview.ProviderSessionID, "")
	parsed.Revision = overview.StateVersion
	return parsed, nil
}

func transcriptCandidateFor(
	ctx context.Context,
	db sessionGetStore,
	overview database.SessionOverview,
	execution *database.SessionOverview,
) (sessionquery.Candidate, bool, error) {
	if execution == nil {
		return sessionquery.TranscriptCandidate(ctx, db, overview)
	}
	candidate := sessionquery.CandidateFromOverview(*execution)
	return candidate, candidate.Path != "", nil
}

// applyExecution folds the transcript row a session executed in into the
// session's summary. Identity and prompt facts stay with the session; usage,
// liveness, working directory and the resume target belong to the provider's
// log, and a value the execution row has wins over the session's.
func applyExecution(item *SessionGetItem, transcript database.SessionOverview) {
	execution := recordFromOverview(transcript)
	item.Execution = &SessionExecution{
		CaptainID: execution.Key, Source: execution.Source, CWD: execution.CWD, Model: execution.Model,
	}
	summary := &item.Summary
	summary.ToolCalls = max(summary.ToolCalls, execution.ToolCalls)
	summary.Messages = max(summary.Messages, execution.Messages)
	if execution.Tokens != nil {
		summary.Tokens = execution.Tokens
	}
	if execution.Context != nil {
		summary.Context = execution.Context
	}
	if execution.CostUSD > 0 {
		summary.CostUSD = execution.CostUSD
	}
	if execution.Live != nil {
		summary.Live = execution.Live
	}
	if summary.StartedAt == nil {
		summary.StartedAt = execution.StartedAt
	}
	if execution.EndedAt != nil {
		summary.EndedAt = execution.EndedAt
	}
	summary.CWD = firstNonEmpty(execution.CWD, summary.CWD)
	summary.Version = firstNonEmpty(execution.Version, summary.Version)
	summary.GitBranch = firstNonEmpty(execution.GitBranch, summary.GitBranch)
	summary.Model = firstNonEmpty(summary.Model, execution.Model)
	summary.DetailAvailable = summary.DetailAvailable || execution.DetailAvailable
	summary.Health = deriveSessionHealth(*summary)
}

// activeSessionChat finds a chat whose run is the session itself (a batch run's
// chat), or one resumed on its provider session.
func activeSessionChat(item SessionGetItem) (*chatSession, bool) {
	if active, ok := promptChats.getRun(item.CaptainID); ok {
		return active, true
	}
	if item.ProviderSessionID == "" {
		return nil, false
	}
	return promptChats.getSession(item.ProviderSessionID)
}

// storedSource loads the aggregate the database holds, when it holds one.
func storedSource(ctx context.Context, db sessionGetStore, overview database.SessionOverview, metadataOnly bool) (*session.Session, error) {
	if overview.MessageCount == 0 {
		return nil, nil
	}
	captainDB, ok := db.(*database.DB)
	if !ok {
		return nil, fmt.Errorf("captain session %s has database messages but its store cannot load the canonical aggregate", overview.ID)
	}
	store, err := sessionquery.New(captainDB)
	if err != nil {
		return nil, err
	}
	loadStored := store.StoredAggregate
	if metadataOnly {
		loadStored = store.StoredMetadata
	}
	stored, err := loadStored(ctx, overview)
	if err != nil {
		return nil, fmt.Errorf("load canonical Captain session %s: %w", overview.ID, err)
	}
	return stored, nil
}

func sessionChatCapabilities(item SessionGetItem) ChatCapabilities {
	capabilities := chatCapabilitiesFor(item.Summary.Provider, item.Summary.ModelMode)
	if source := resumeTargetOf(item).Source; source == "claude" || source == "codex" {
		capabilities.Resume = true
	}
	return capabilities
}

// foldDetailUsage fills what the store has not projected yet from the composed
// detail, so the summary agrees with the transcript it heads. An API run's
// transcript reaches the session overview only when a monitor next ingests it;
// until then the overview reports no tokens, cost or tool calls for a session
// whose transcript has all three. A projected value is kept.
func foldDetailUsage(summary *SessionRecord, detail *session.Session) {
	summary.ToolCalls = max(summary.ToolCalls, session.CountToolParts(detail.Messages))
	if summary.Tokens == nil && detail.Usage.TotalTokens() > 0 {
		summary.Tokens = &SessionTokensWire{
			InputTokens: detail.Usage.InputTokens, OutputTokens: detail.Usage.OutputTokens,
			CacheReadTokens: detail.Usage.CacheReadTokens, CacheCreationTokens: detail.Usage.CacheWriteTokens,
			TotalTokens: detail.Usage.TotalTokens(),
		}
	}
	if summary.CostUSD == 0 {
		summary.CostUSD = detail.Cost.Total()
	}
	summary.Health = deriveSessionHealth(*summary)
}

// applyLaunchPermissionMode falls back to the posture a captain-launched run
// started in when its transcript recorded no switch (Claude writes a
// permission-mode entry only on a change), so a continued session starts where
// the previous one ran.
func applyLaunchPermissionMode(detail *session.Session) error {
	if detail.PermissionMode != "" || len(detail.Prompt) == 0 {
		return nil
	}
	var spec struct {
		Permissions api.Permissions `json:"permissions"`
	}
	if err := json.Unmarshal(detail.Prompt, &spec); err != nil {
		return fmt.Errorf("decode launch spec permissions: %w", err)
	}
	detail.PermissionMode = spec.Permissions.Mode
	return nil
}

func enrichSessionDetail(detail *session.Session, summary SessionRecord) {
	if detail.Provider == "" {
		detail.Provider = summary.Provider
	}
	if detail.Model == "" {
		detail.Model = summary.Model
	}
	if detail.ModelMode == "" {
		detail.ModelMode = api.RuntimeMode(summary.ModelMode)
	}
	if detail.ExecutionMode == "" {
		detail.ExecutionMode = detail.ModelMode
	}
	if detail.ReasoningEffort == "" {
		detail.ReasoningEffort = summary.ReasoningEffort
	}
	if summary.Live != nil {
		detail.Live = &session.LiveProcess{
			PID: summary.Live.PID, Status: summary.Live.Status, Active: summary.Live.Active,
			CPUPercent: summary.Live.CPUPercent, MemoryPercent: summary.Live.MemoryPercent,
			StartedAt: summary.Live.StartedAt, CWD: summary.Live.CWD, Command: summary.Live.Command,
		}
	}
	for i := range detail.Turns {
		if detail.Turns[i].Mode == "" {
			detail.Turns[i].Mode = summary.ModelMode
			detail.Turns[i].ModelProvider = summary.Provider
		}
		if detail.Turns[i].ReasoningEffort == "" {
			detail.Turns[i].ReasoningEffort = summary.ReasoningEffort
		}
	}
}

// Pretty renders the flat list form. NOTE: terminal and HTML output do not go
// through here — clicky's TryTypedValue matches TreeMixin before Pretty, so
// Tree below wins for any formatter-driven render. Both delegate to
// SessionGetItem.Pretty, which is where per-session layout changes belong.
func (r SessionGetResult) Pretty() clickyapi.Text {
	list := clicky.List()
	list.Unstyled = true
	list.MaxInline = 1
	for i := range r.Sessions {
		list.Items = append(list.Items, sessionGetListItem{text: r.Sessions[i].Pretty()})
	}
	return clickyapi.Text{}.Add(list)
}

// Tree roots the forest at every session whose parent is absent from the
// result set, not only at sessions with no parent at all. Resolving a provider
// session ID that exists under several sources (the schema allows one row per
// source) returns a mid-thread slice whose parents all live outside the slice,
// and anchoring roots at "" alone rendered that slice as an empty forest.
func (r SessionGetResult) Tree() clickyapi.TreeNode {
	byParent := map[string][]SessionGetItem{}
	present := make(map[string]struct{}, len(r.Sessions))
	for i := range r.Sessions {
		byParent[r.Sessions[i].ParentSessionID] = append(byParent[r.Sessions[i].ParentSessionID], r.Sessions[i])
		present[r.Sessions[i].CaptainID] = struct{}{}
	}
	children := make([]clickyapi.TreeNode, 0, len(r.Sessions))
	rendered := map[string]struct{}{}
	addRoot := func(item SessionGetItem) {
		node := sessionGetTreeNode{
			item: item, byParent: byParent, seen: map[string]struct{}{item.CaptainID: {}},
		}
		markRendered(node, rendered)
		children = append(children, node)
	}
	for i := range r.Sessions {
		if _, parented := present[r.Sessions[i].ParentSessionID]; !parented {
			addRoot(r.Sessions[i])
		}
	}
	// Every session must appear once. Only a parent cycle can leave one
	// unreachable from the roots above, so promote whatever is left over rather
	// than dropping it from the render.
	for i := range r.Sessions {
		if _, shown := rendered[r.Sessions[i].CaptainID]; !shown {
			addRoot(r.Sessions[i])
		}
	}
	return &clickyapi.ConcreteBranchNode{Children: children}
}

func markRendered(node sessionGetTreeNode, rendered map[string]struct{}) {
	rendered[node.item.CaptainID] = struct{}{}
	for _, child := range node.GetChildren() {
		markRendered(child.(sessionGetTreeNode), rendered)
	}
}

type sessionGetTreeNode struct {
	item     SessionGetItem
	byParent map[string][]SessionGetItem
	// seen carries the ancestors already rendered on this branch so a cyclic
	// parent reference cannot recurse forever now that roots are derived.
	seen map[string]struct{}
}

func (n sessionGetTreeNode) Pretty() clickyapi.Text { return n.item.Pretty() }

func (n sessionGetTreeNode) GetChildren() []clickyapi.TreeNode {
	items := n.byParent[n.item.CaptainID]
	children := make([]clickyapi.TreeNode, 0, len(items))
	for i := range items {
		if _, cycle := n.seen[items[i].CaptainID]; cycle {
			continue
		}
		seen := make(map[string]struct{}, len(n.seen)+1)
		for id := range n.seen {
			seen[id] = struct{}{}
		}
		seen[items[i].CaptainID] = struct{}{}
		children = append(children, sessionGetTreeNode{item: items[i], byParent: n.byParent, seen: seen})
	}
	return children
}

func (i SessionGetItem) Pretty() clickyapi.Text {
	text := clickyapi.Text{}.
		Append("Captain ", "text-muted").
		Append(i.CaptainID, "font-bold text-blue-600")
	if strings.TrimSpace(i.Host) != "" {
		text = text.Append("  "+i.Host, "text-muted")
	}
	// The detail body opens with its own header and Summary rows carrying
	// source, project, cwd and the provider session id, so repeating them here
	// would duplicate four of the first eight lines of output.
	if i.DetailAvailable {
		return text.NewLine().NewLine().Add(i.Detail.Pretty()).Add(i.hiddenRowsNotice())
	}
	if i.Summary.Source != "" {
		text = text.Append("  ", "").Append(strings.ToUpper(i.Summary.Source), "text-muted")
	}
	for _, metadata := range []struct{ label, value string }{
		{label: "Title", value: i.Summary.Title},
		{label: "Provider session", value: i.ProviderSessionID},
		{label: "Project", value: i.Summary.Project},
		{label: "CWD", value: i.Summary.CWD},
	} {
		if strings.TrimSpace(metadata.value) != "" {
			text = text.NewLine().
				Append("  "+metadata.label+": ", "text-muted").
				Append(metadata.value, "")
		}
	}
	if i.Aggregate {
		return text.NewLine().Append("  Aggregate session; child results are shown below", "text-muted")
	}
	return text.NewLine().Append("  Transcript: unavailable", "text-amber-600")
}

// hiddenRowsNotice reports messages dropped between the session's full count
// and the rendered transcript so a bounded view never reads as the whole
// session. See transcriptNotice for how the causes are attributed.
func (i SessionGetItem) hiddenRowsNotice() clickyapi.Text {
	if !i.DetailAvailable {
		return clickyapi.Text{}
	}
	return i.notice.text(len(i.Detail.Messages))
}

type sessionGetListItem struct {
	text clickyapi.Text
}

func (i sessionGetListItem) String() string   { return i.text.String() + "\n" }
func (i sessionGetListItem) ANSI() string     { return i.text.ANSI() }
func (i sessionGetListItem) HTML() string     { return i.text.HTML() }
func (i sessionGetListItem) Markdown() string { return i.text.Markdown() }

// pageSessionTranscript windows both transcript collections: the last Tail
// rows, or an Offset/Limit slice from the start. Events are windowed alongside
// messages because provider state rows (titles, skill listings, prompt
// checkpoints) grow with the session and would otherwise ignore the window
// entirely — a --tail 10 could still emit hundreds of event lines.
//
// Before pages history instead: the messages ahead of that message id, the
// last Limit of them when Limit is set. Events carry no position relative to a
// message, so such a page has none; the newest page already held them.
func pageSessionTranscript(s *session.Session, opts SessionGetOptions) error {
	full := session.TranscriptWindow{
		Messages: len(s.Messages), Events: len(s.Events),
		ToolCalls: session.CountToolParts(s.Messages),
	}
	if opts.Before != "" {
		if opts.Tail > 0 || opts.Offset > 0 {
			return fmt.Errorf("%w: before cannot be combined with tail or offset", database.ErrInvalidSession)
		}
		cursor := slices.IndexFunc(s.Messages, func(message session.Message) bool { return message.ID == opts.Before })
		if cursor == -1 {
			return fmt.Errorf("%w: no message %q in session %s", database.ErrInvalidSession, opts.Before, s.ID)
		}
		s.Messages = pageTranscriptRows(s.Messages[:cursor], SessionGetOptions{Tail: opts.Limit})
		s.Events = nil
	} else {
		s.Messages = pageTranscriptRows(s.Messages, opts)
		s.Events = pageTranscriptRows(s.Events, opts)
	}
	summarizePagedTurns(s, opts)
	// Recorded only when rows were actually dropped, so summaries of a complete
	// transcript stay free of window annotations.
	if len(s.Messages) != full.Messages || len(s.Events) != full.Events {
		if s.Window == nil {
			s.Window = &full
		}
	}
	return nil
}

func summarizePagedTurns(detail *session.Session, opts SessionGetOptions) {
	if opts.Tail > 0 || opts.Limit > 0 || opts.Offset > 0 || opts.Before != "" {
		detail.Turns = session.TurnSummaries(detail.Turns)
	}
}

func pageTranscriptRows[T any](rows []T, opts SessionGetOptions) []T {
	if opts.Tail > 0 {
		if len(rows) > opts.Tail {
			return rows[len(rows)-opts.Tail:]
		}
		return rows
	}
	if opts.Offset <= 0 && opts.Limit <= 0 {
		return rows
	}
	offset := max(opts.Offset, 0)
	if offset >= len(rows) {
		return nil
	}
	rows = rows[offset:]
	if opts.Limit > 0 && len(rows) > opts.Limit {
		rows = rows[:opts.Limit]
	}
	return rows
}
