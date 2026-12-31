package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/internal/snapshots"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/deliver"
	sessionquery "github.com/flanksource/captain/pkg/session/query"
	"github.com/flanksource/clicky/cache/swr"
)

type sessionOverviewStore = sessionquery.OverviewStore

type sessionListStore interface {
	ListSessionSummaries(context.Context, database.SessionListFilter) (database.SessionListPage, error)
}

// sessionRecordQuery narrows the DB-backed session record list.
type sessionRecordQuery struct {
	Source         string // "all", "claude", or "codex"
	ProjectRoot    string
	Query          string
	LiveOnly       bool
	LoadedCodex    map[string]string
	CodexHost      string
	ActivityFrom   *time.Time
	ActivityBefore *time.Time
	Limit          int
	Cursor         string
}

type sessionRecordPage struct {
	Records    []SessionRecord
	Total      int
	NextCursor string
}

// dbSessionRecords projects the bounded list-specific database shape onto the
// SessionRecord wire type. Transcript/detail metrics remain on the overview
// path used by session get.
func dbSessionRecords(ctx context.Context, db sessionListStore, q sessionRecordQuery) (sessionRecordPage, error) {
	// The serve cache holds rows of the monitored database only.
	if monitored, ok := db.(*database.DB); ok {
		if page, cached, err := cachedSessionRecords(ctx, monitored, q); err != nil || cached {
			return page, err
		}
	}
	filter := q.filter()
	filter.Limit, filter.Cursor, filter.IncludeTotal = q.Limit, q.Cursor, true
	cache := SessionCacheFromContext(ctx)
	_, monitored := db.(*database.DB)
	var page database.SessionListPage
	var err error
	if cache != nil && monitored {
		page, err = cache.ListSessionSummaries(ctx, filter)
	} else {
		policy := snapshots.Pages
		if q.LiveOnly {
			policy = snapshots.Live
		}
		policy.Force = true
		key, keyErr := json.Marshal(filter)
		if keyErr != nil {
			return sessionRecordPage{}, keyErr
		}
		page, err = swr.LoadLocal(ctx, snapshots.Pool, policy, fmt.Sprintf("direct/%p/%s", db, key), func(ctx context.Context) (database.SessionListPage, error) {
			return db.ListSessionSummaries(ctx, filter)
		})
	}
	if err != nil {
		return sessionRecordPage{}, err
	}
	records := make([]SessionRecord, len(page.Rows))
	for i := range page.Rows {
		records[i] = q.record(page.Rows[i])
	}
	return sessionRecordPage{Records: records, Total: int(page.Total), NextCursor: page.NextCursor}, nil
}

func (q sessionRecordQuery) filter() database.SessionListFilter {
	roots := make(map[string]string, len(q.LoadedCodex))
	for id, home := range q.LoadedCodex {
		roots[id] = filepath.Join(home, "sessions") + string(filepath.Separator)
	}
	filter := database.SessionListFilter{
		ProjectRoot: q.ProjectRoot, Query: q.Query, RootsOnly: true, LiveOnly: q.LiveOnly,
		LoadedCodexIDs: slices.Sorted(maps.Keys(q.LoadedCodex)), CodexHost: q.CodexHost,
		LoadedCodexRoots: roots,
		ActivityFrom:     q.ActivityFrom, ActivityBefore: q.ActivityBefore,
	}
	if q.Source != "all" {
		filter.Source = q.Source
	}
	return filter
}

func (q sessionRecordQuery) daemonHome(row database.SessionListSummary) string {
	if row.Source != "codex" || row.ProviderSessionID == nil {
		return ""
	}
	id := *row.ProviderSessionID
	home := q.LoadedCodex[id]
	if home == "" || row.HostID == q.CodexHost {
		return home
	}
	// DHCP can change the host name while a thread stays loaded in the same daemon.
	root := filepath.Join(home, "sessions") + string(filepath.Separator)
	if row.Path != nil && strings.HasPrefix(*row.Path, root) && strings.HasSuffix(*row.Path, "-"+id+".jsonl") {
		return home
	}
	return ""
}

func (q sessionRecordQuery) record(row database.SessionListSummary) SessionRecord {
	record := recordFromOverview(overviewFromSummary(row))
	record.hostID = stringOr(row.ProcessHostID, row.HostID)
	if home := q.daemonHome(row); home != "" && record.Live == nil {
		record.Live = &SessionLiveWire{
			Active: true, Status: row.ActivityState, SessionID: record.ID, CWD: record.CWD,
			SessionFile: stringOr(row.HistoryFile, stringOr(row.Path, "")), LastActivity: row.LastActivityAt,
			Environment: map[string]string{deliver.EnvCodexHome: home},
		}
		record.Health = deriveSessionHealth(record)
	}
	return record
}

func dbAllSessionRecords(ctx context.Context, db sessionListStore, query sessionRecordQuery) (sessionRecordPage, error) {
	query.Cursor = ""
	result := sessionRecordPage{}
	seen := map[string]struct{}{}
	for {
		page, err := dbSessionRecords(ctx, db, query)
		if err != nil {
			return sessionRecordPage{}, err
		}
		if result.Total == 0 {
			result.Total = page.Total
		}
		result.Records = append(result.Records, page.Records...)
		if page.NextCursor == "" {
			return result, nil
		}
		if _, ok := seen[page.NextCursor]; ok {
			return sessionRecordPage{}, fmt.Errorf("captain session pagination repeated cursor %q", page.NextCursor)
		}
		seen[page.NextCursor] = struct{}{}
		query.Cursor = page.NextCursor
	}
}

// resolveOverviewsByIdentity resolves sessions by Captain UUID or
// provider-session-id prefix.
func resolveOverviewsByIdentity(ctx context.Context, db sessionOverviewStore, id string) ([]database.SessionOverview, error) {
	return sessionquery.Resolve(ctx, db, id)
}

func overviewGitBranch(overview database.SessionOverview) string {
	if len(overview.Git) == 0 {
		return ""
	}
	var git struct {
		Branch string `json:"branch"`
	}
	_ = json.Unmarshal(overview.Git, &git)
	return git.Branch
}

func stringOr(value *string, fallback string) string {
	if value != nil && *value != "" {
		return *value
	}
	return fallback
}

func overviewFromSummary(summary database.SessionListSummary) database.SessionOverview {
	return database.SessionOverview{
		ID: summary.ID, ProviderSessionID: summary.ProviderSessionID, Source: summary.Source,
		Provider: summary.Provider, HostID: summary.HostID, ParentSessionID: summary.ParentSessionID,
		RootSessionID: summary.RootSessionID, Path: summary.Path, HistoryFile: summary.HistoryFile,
		Project: summary.Project, CWD: summary.CWD, Title: summary.Title, InitialPrompt: summary.InitialPrompt,
		Slug: summary.Slug, CLIVersion: summary.CLIVersion, LifecycleStatus: summary.LifecycleStatus,
		ActivityState: summary.ActivityState, Git: summary.Git, Metadata: summary.Metadata, StartedAt: summary.StartedAt, EndedAt: summary.EndedAt,
		LastActivityAt: summary.LastActivityAt, PID: summary.PID, ProcessStatus: summary.ProcessStatus,
		ProcessCommand: summary.ProcessCommand, ProcessCWD: summary.ProcessCWD,
		ProcessStartedAt: summary.ProcessStartedAt, ProcessSampledAt: summary.ProcessSampledAt,
		LastHeartbeatAt: summary.LastHeartbeatAt, LeaseOwner: summary.LeaseOwner,
		LeaseExpiresAt: summary.LeaseExpiresAt, ProcessActive: summary.ProcessActive,
		CPUPercent: summary.CPUPercent, MemoryPercent: summary.MemoryPercent, Model: summary.Model,
		ModelProvider: summary.ModelProvider, ModelMode: summary.ModelMode,
		Effort: summary.Effort, ContextTokens: summary.ContextTokens,
		ContextWindowTokens: summary.ContextWindowTokens, ContextFreePercent: summary.ContextFreePercent,
		InputTokens: summary.InputTokens, OutputTokens: summary.OutputTokens,
		CacheReadTokens: summary.CacheReadTokens, CacheWriteTokens: summary.CacheWriteTokens,
		TotalTokens: summary.TotalTokens, CostUSD: summary.CostUSD,
		MessageCount: summary.MessageCount, ToolCallCount: summary.ToolCallCount,
	}
}

// recordFromOverview projects one overview row to the SessionRecord wire shape.
func recordFromOverview(overview database.SessionOverview) SessionRecord {
	overview = overview.UTC()
	metadata := session.DecodeMetadata(overview.Metadata)
	path := stringOr(overview.HistoryFile, stringOr(overview.Path, ""))
	id := stringOr(overview.ProviderSessionID, overview.ID.String())
	record := SessionRecord{
		Key:             overview.ID.String(),
		ID:              id,
		Source:          overview.Source,
		Project:         stringOr(overview.Project, ""),
		Slug:            stringOr(overview.Slug, ""),
		Title:           overview.DisplayTitle(),
		Name:            metadata.Name,
		InitialPrompt:   stringOr(overview.InitialPrompt, ""),
		StartedAt:       overview.StartedAt,
		EndedAt:         overview.LastActivityAt,
		Model:           stringOr(overview.Model, metadata.Model),
		ReasoningEffort: stringOr(overview.Effort, ""),
		Version:         stringOr(overview.CLIVersion, ""),
		GitBranch:       overviewGitBranch(overview),
		Provider:        firstNonEmpty(overview.Provider, metadata.Provider),
		ModelMode:       stringOr(overview.ModelMode, ""),
		LifecycleStatus: string(overview.LifecycleStatus),
		CWD:             stringOr(overview.CWD, ""),
		ToolCalls:       int(overview.ToolCallCount),
		Messages:        int(overview.MessageCount),
		DetailAvailable: path != "" || overview.PromptRunCount > 0,
		CostUSD:         overview.CostUSD,
	}
	if record.EndedAt == nil {
		record.EndedAt = overview.EndedAt
	}
	if overview.TotalTokens > 0 {
		record.Tokens = &SessionTokensWire{
			InputTokens:         int(overview.InputTokens),
			OutputTokens:        int(overview.OutputTokens),
			CacheReadTokens:     int(overview.CacheReadTokens),
			CacheCreationTokens: int(overview.CacheWriteTokens),
			TotalTokens:         int(overview.TotalTokens),
		}
	}
	if overview.ContextTokens != nil && overview.ContextWindowTokens != nil && overview.ContextFreePercent != nil {
		record.Context = &SessionContextWire{
			UsedTokens: int(*overview.ContextTokens), WindowTokens: int(*overview.ContextWindowTokens), FreePercent: *overview.ContextFreePercent,
		}
	}
	if overview.ProcessActive {
		record.Live = liveWireFromOverview(overview, id, path)
		if record.CWD == "" {
			record.CWD = stringOr(overview.ProcessCWD, "")
		}
	} else if overview.Source == api.TranscriptSourceAmp &&
		(overview.ActivityState == "working" || overview.ActivityState == "approval") {
		// An Amp thread runs on Amp's servers; its reported state is its liveness.
		record.Live = &SessionLiveWire{
			Status: overview.ActivityState, Active: true, SessionID: id, SessionFile: path,
			LastActivity: overview.LastActivityAt,
		}
	}
	record.Health = deriveSessionHealth(record)
	return record
}

func liveWireFromOverview(overview database.SessionOverview, id, path string) *SessionLiveWire {
	status := stringOr(overview.ProcessStatus, "")
	_, active := processLiveStatus(status)
	live := &SessionLiveWire{
		Status:          status,
		Active:          active,
		CWD:             stringOr(overview.ProcessCWD, ""),
		Command:         stringOr(overview.ProcessCommand, ""),
		SessionID:       id,
		SessionFile:     path,
		StartedAt:       overview.ProcessStartedAt,
		SampledAt:       overview.ProcessSampledAt,
		LastHeartbeatAt: overview.LastHeartbeatAt,
		LeaseOwner:      stringOr(overview.LeaseOwner, ""),
		LeaseExpiresAt:  overview.LeaseExpiresAt,
		LastActivity:    overview.LastActivityAt,
	}
	if overview.PID != nil {
		live.PID = int(*overview.PID)
	}
	if overview.CPUPercent != nil {
		live.CPUPercent = *overview.CPUPercent
	}
	if overview.MemoryPercent != nil {
		live.MemoryPercent = *overview.MemoryPercent
	}
	return live
}

// processLiveStatus mirrors the monitor's ps-stat classification: zombies and
// stopped processes are present but not active.
func processLiveStatus(status string) (string, bool) {
	switch status {
	case "zombie", "stopped", "exited":
		return status, false
	case "":
		return status, false
	default:
		return status, true
	}
}
