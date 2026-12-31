package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	sessionprocess "github.com/flanksource/captain/pkg/session/process"
)

type SessionListOptions struct {
	Full    bool      `flag:"full" help:"Load all live sessions, ignoring the page limit"`
	View    string    `flag:"view" help:"Session projection: summary or picker"`
	Live    bool      `flag:"live" help:"Only live sessions, including health and process details"`
	Source  string    `flag:"source" help:"Filter source: all, claude, codex, amp" default:"all"`
	All     bool      `flag:"all" help:"Include sessions from all projects" short:"a"`
	Project string    `flag:"project" help:"Restrict sessions to an explicit project path"`
	Query   string    `flag:"q" help:"Search session id, model, cwd, branch, or provider"`
	From    time.Time `flag:"from" help:"Only include sessions updated at or after this timestamp"`
	Before  time.Time `flag:"before" help:"Only include sessions updated before this timestamp"`
	Limit   int       `flag:"limit" help:"Maximum sessions to return" default:"100" short:"l"`
	Cursor  string    `flag:"cursor" help:"Continue after an opaque session-list cursor"`
}

type SessionGetOptions struct {
	ID         string   `flag:"id" args:"true" help:"Session id (full or unambiguous prefix)"`
	Tools      []string `flag:"tool" help:"Filter transcript by tool patterns" short:"t"`
	Categories []string `flag:"category" help:"Filter transcript by category patterns" short:"c"`
	Offset     int      `flag:"offset" help:"Skip this many transcript rows from the start"`
	Limit      int      `flag:"limit" help:"Maximum transcript rows to return; 0 means all" default:"200" short:"l"`
	Tail       int      `flag:"tail" help:"Return only the last N transcript rows (overrides offset/limit)"`
	Before     string   `flag:"before" help:"Return the messages before this message id; with --limit, only the last N of them (events are omitted)"`
	Follow     bool     `flag:"follow" help:"Print the whole transcript, then each message as it arrives, until the session ends"`
	// Primary returns only the session the id names — the only match, or the
	// root of the thread a root id expands to — hydrating nothing else and
	// skipping browser discovery. Readers that serialize one session set it.
	Primary    bool
	readPage   bool
	resumeOnly bool
}

func (SessionGetOptions) GetName() string { return "get <id>" }

type SessionListResult struct {
	Summary    *SessionDashboardWire      `json:"summary,omitempty"`
	Database   *SessionDatabaseStatusWire `json:"database,omitempty"`
	Sessions   []SessionRecord            `json:"sessions"`
	Total      int                        `json:"total"`
	Source     string                     `json:"source"`
	Scope      string                     `json:"scope"`
	Project    string                     `json:"project,omitempty"`
	NextCursor string                     `json:"nextCursor,omitempty"`
}

// SessionLiveResult selects the CLI's diagnostics renderer.
type SessionLiveResult SessionListResult

type SessionRecord struct {
	PromptPreview   string              `json:"promptPreview,omitempty"`
	Key             string              `json:"key"`
	ID              string              `json:"id"`
	Source          string              `json:"source"`
	Project         string              `json:"project,omitempty"`
	Slug            string              `json:"slug,omitempty"`
	Title           string              `json:"title,omitempty"`
	Name            string              `json:"name,omitempty"`
	InitialPrompt   string              `json:"initialPrompt,omitempty"`
	StartedAt       *time.Time          `json:"startedAt,omitempty"`
	EndedAt         *time.Time          `json:"endedAt,omitempty"`
	Model           string              `json:"model,omitempty"`
	ReasoningEffort string              `json:"reasoningEffort,omitempty"`
	Version         string              `json:"version,omitempty"`
	GitBranch       string              `json:"gitBranch,omitempty"`
	Provider        string              `json:"provider,omitempty"`
	ModelMode       string              `json:"modelMode,omitempty"`
	LifecycleStatus string              `json:"lifecycleStatus,omitempty"`
	CWD             string              `json:"cwd,omitempty"`
	ToolCalls       int                 `json:"toolCalls"`
	Messages        int                 `json:"messages"`
	DetailAvailable bool                `json:"detailAvailable"`
	Tokens          *SessionTokensWire  `json:"tokens,omitempty"`
	Context         *SessionContextWire `json:"context,omitempty"`
	CostUSD         float64             `json:"costUsd,omitempty"`
	Live            *SessionLiveWire    `json:"live,omitempty"`
	Health          []SessionHealthWire `json:"health,omitempty"`
	// hostID is the host the session's process runs on, or the one that first
	// recorded the session when it has no process.
	hostID string
}

type SessionTokensWire struct {
	InputTokens         int `json:"inputTokens,omitempty"`
	OutputTokens        int `json:"outputTokens,omitempty"`
	CacheReadTokens     int `json:"cacheReadTokens,omitempty"`
	CacheCreationTokens int `json:"cacheCreationTokens,omitempty"`
	TotalTokens         int `json:"totalTokens,omitempty"`
}

type SessionContextWire struct {
	UsedTokens   int `json:"usedTokens"`
	WindowTokens int `json:"windowTokens"`
	FreePercent  int `json:"freePercent"`
}

type SessionLiveWire struct {
	PID             int        `json:"pid,omitempty"`
	PPID            int        `json:"ppid,omitempty"`
	Status          string     `json:"status,omitempty"`
	Active          bool       `json:"active"`
	CPUPercent      float64    `json:"cpuPercent,omitempty"`
	MemoryPercent   float64    `json:"memoryPercent,omitempty"`
	RSSBytes        uint64     `json:"rssBytes,omitempty"`
	StartedAt       *time.Time `json:"startedAt,omitempty"`
	SampledAt       *time.Time `json:"sampledAt,omitempty"`
	LastHeartbeatAt *time.Time `json:"lastHeartbeatAt,omitempty"`
	LeaseOwner      string     `json:"leaseOwner,omitempty"`
	LeaseExpiresAt  *time.Time `json:"leaseExpiresAt,omitempty"`
	CWD             string     `json:"cwd,omitempty"`
	Command         string     `json:"command,omitempty"`
	// Environment carries the session-bearing variables sampled off the
	// process (CLAUDE_CODE_SESSION_ID, CODEX_THREAD_ID, CMUX_*,
	// AGENT_BROWSER_*), and every variable when a PID was inspected directly.
	Environment  map[string]string `json:"environment,omitempty"`
	SessionID    string            `json:"sessionId,omitempty"`
	AgentIDs     []string          `json:"agentIds,omitempty"`
	LastActivity *time.Time        `json:"lastActivity,omitempty"`
	SessionFile  string            `json:"sessionFile,omitempty"`
	Surface      *CmuxSurface      `json:"surface,omitempty"`
}

// CmuxSurface identifies the cmux multiplexer surface hosting an agent process.
// SurfaceID/WorkspaceID/… are derived from the process's CMUX_* environment
// variables; Title/Workspace are the authoritative names joined from cmux itself.
type CmuxSurface = sessionprocess.Surface

type SessionHealthWire struct {
	Kind     string `json:"kind"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

type SessionDashboardWire struct {
	TotalSessions       int     `json:"totalSessions"`
	LiveSessions        int     `json:"liveSessions"`
	ActiveSessions      int     `json:"activeSessions"`
	StoppedSessions     int     `json:"stoppedSessions"`
	AlertSessions       int     `json:"alertSessions"`
	InputTokens         int     `json:"inputTokens,omitempty"`
	OutputTokens        int     `json:"outputTokens,omitempty"`
	CacheReadTokens     int     `json:"cacheReadTokens,omitempty"`
	CacheCreationTokens int     `json:"cacheCreationTokens,omitempty"`
	TotalTokens         int     `json:"totalTokens,omitempty"`
	CostUSD             float64 `json:"costUsd,omitempty"`
	LowestContextFree   *int    `json:"lowestContextFree,omitempty"`
}

func (t SessionTokensWire) String() string {
	if t.TotalTokens > 0 {
		return compactSessionInt(t.TotalTokens)
	}
	total := t.InputTokens + t.OutputTokens + t.CacheReadTokens + t.CacheCreationTokens
	if total > 0 {
		return compactSessionInt(total)
	}
	return ""
}

func (c SessionContextWire) String() string {
	if c.WindowTokens > 0 {
		return fmt.Sprintf("%d%% free", c.FreePercent)
	}
	if c.FreePercent > 0 {
		return fmt.Sprintf("%d%% free", c.FreePercent)
	}
	return ""
}

func (l SessionLiveWire) String() string {
	if l.PID == 0 && l.Status == "" && l.Command == "" {
		return ""
	}
	parts := make([]string, 0, 6)
	if l.PID > 0 {
		parts = append(parts, fmt.Sprintf("pid %d", l.PID))
	}
	if l.Status != "" {
		parts = append(parts, l.Status)
	}
	if l.CPUPercent > 0 {
		parts = append(parts, fmt.Sprintf("%.1f%% cpu", l.CPUPercent))
	}
	if l.MemoryPercent > 0 {
		parts = append(parts, fmt.Sprintf("%.1f%% mem", l.MemoryPercent))
	}
	if len(l.AgentIDs) > 0 {
		parts = append(parts, fmt.Sprintf("%d agents", len(l.AgentIDs)))
	}
	if l.Surface != nil && l.Surface.SurfaceID != "" {
		parts = append(parts, "cmux:"+shortSessionID(l.Surface.SurfaceID))
	}
	if command := compactSessionCommand(l.Command); command != "" {
		parts = append(parts, command)
	}
	return strings.Join(parts, " ")
}

func (h SessionHealthWire) String() string {
	if h.Kind == "" {
		return h.Message
	}
	if h.Severity == "" {
		return h.Kind
	}
	return h.Severity + ":" + h.Kind
}

func compactSessionCommand(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	base := filepath.Base(strings.Trim(fields[0], `"'`))
	if len(fields) > 1 {
		return base + " ..."
	}
	return base
}

func compactSessionInt(value int) string {
	switch {
	case value >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(value)/1_000_000)
	case value >= 1_000:
		return fmt.Sprintf("%dk", value/1_000)
	default:
		return fmt.Sprintf("%d", value)
	}
}

func projectSession(row SessionRecord, view string) SessionRecord {
	if view == "picker" {
		return SessionRecord{Key: row.Key, ID: row.ID, Source: row.Source, Project: row.Project, Slug: row.Slug, Title: row.Title, Model: row.Model, GitBranch: row.GitBranch, DetailAvailable: row.DetailAvailable}
	}
	if view == "summary" {
		preview := []rune(strings.Join(strings.Fields(row.InitialPrompt), " "))
		row.PromptPreview = string(preview[:min(160, len(preview))])
		row.InitialPrompt = ""
	}
	return row
}

func RunSessionList(ctx context.Context, opts SessionListOptions) (SessionListResult, error) {
	if opts.View != "" && opts.View != "summary" && opts.View != "picker" {
		return SessionListResult{}, fmt.Errorf("unknown session view %q", opts.View)
	}
	list := listHistory
	if opts.Live {
		list = listLive
	} else if opts.Full {
		return SessionListResult{}, fmt.Errorf("--full requires live sessions")
	}
	result, err := list(ctx, opts)
	if err != nil {
		return SessionListResult{}, err
	}
	for i, row := range result.Sessions {
		result.Sessions[i] = projectSession(row, opts.View)
	}
	return result, nil
}

func listHistory(ctx context.Context, opts SessionListOptions) (SessionListResult, error) {
	source, err := normalizeSessionSource(opts.Source)
	if err != nil {
		return SessionListResult{}, err
	}
	activityFrom, activityBefore, err := sessionActivityRange(opts.From, opts.Before)
	if err != nil {
		return SessionListResult{}, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return SessionListResult{}, err
	}

	scope, projectRoot, _ := resolveSessionScope(cwd, opts.All, opts.Project)
	db, err := freshenSessionDB(ctx)
	if err != nil {
		return SessionListResult{}, err
	}
	page, err := dbSessionRecords(ctx, db, sessionRecordQuery{
		Source: source, ProjectRoot: projectRoot, Query: opts.Query, Limit: opts.Limit, Cursor: opts.Cursor,
		ActivityFrom: activityFrom, ActivityBefore: activityBefore,
	})
	if err != nil {
		return SessionListResult{}, err
	}
	return SessionListResult{
		Sessions:   page.Records,
		Total:      page.Total,
		Source:     source,
		Scope:      scope,
		Project:    projectResultValue(scope, projectRoot),
		NextCursor: page.NextCursor,
	}, nil
}

func sessionActivityRange(from, before time.Time) (*time.Time, *time.Time, error) {
	if !from.IsZero() && !before.IsZero() && !from.Before(before) {
		return nil, nil, fmt.Errorf("session activity from must be earlier than before")
	}
	var activityFrom, activityBefore *time.Time
	if !from.IsZero() {
		activityFrom = &from
	}
	if !before.IsZero() {
		activityBefore = &before
	}
	return activityFrom, activityBefore, nil
}

func normalizeSessionSource(source string) (string, error) {
	source = strings.ToLower(strings.TrimSpace(source))
	switch source {
	case "", "all":
		return "all", nil
	case "claude", "codex", "amp":
		return source, nil
	default:
		return "", fmt.Errorf("invalid source %q: expected all, claude, codex, or amp", source)
	}
}

func normalizeSessionProject(project string) string {
	project = strings.TrimSpace(project)
	if project == "" || strings.EqualFold(project, "all") {
		return ""
	}
	if abs, err := filepath.Abs(project); err == nil {
		project = abs
	}
	return filepath.Clean(project)
}

func resolveSessionScope(cwd string, all bool, project string) (scope string, projectRoot string, searchAll bool) {
	if project = normalizeSessionProject(project); project != "" {
		return "project", sessionProjectRoot(project), true
	}
	if all {
		return "all", "", true
	}
	return "current", sessionProjectRoot(cwd), false
}

func projectResultValue(scope, projectRoot string) string {
	if scope == "project" {
		return projectRoot
	}
	return ""
}

func sessionMatchesQuery(record SessionRecord, query string) bool {
	query = strings.ToLower(strings.TrimSpace(query))
	if query == "" {
		return true
	}
	values := []string{
		record.Key,
		record.ID,
		record.Source,
		record.Project,
		record.Title,
		record.InitialPrompt,
		record.Model,
		record.ReasoningEffort,
		record.Version,
		record.GitBranch,
		record.Provider,
		record.CWD,
		filepath.Base(record.CWD),
	}
	for _, value := range values {
		if strings.Contains(strings.ToLower(value), query) {
			return true
		}
	}
	if liveMatchesQuery(record.Live, query) || healthMatchesQuery(record.Health, query) {
		return true
	}
	return false
}

func sessionSortTime(record SessionRecord) time.Time {
	if record.EndedAt != nil {
		return *record.EndedAt
	}
	if record.StartedAt != nil {
		return *record.StartedAt
	}
	return time.Time{}
}
