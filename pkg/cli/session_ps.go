package cli

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/cmux"
	sessionprocess "github.com/flanksource/captain/pkg/session/process"
	"github.com/flanksource/clicky/api"
	rpchttp "github.com/flanksource/clicky/rpc/http"
)

type PSOptions struct {
	// PIDs is []string rather than []int because clicky's CLI flag binder only
	// feeds positional args to string and []string fields — int and []int
	// fields silently bind their zero value (flags/assignment.go).
	PIDs    []string `args:"true" help:"Inspect these process IDs instead of scanning for agent sessions"`
	Source  string   `flag:"source" help:"Filter source: all, claude, codex, amp" default:"all"`
	All     bool     `flag:"all" help:"Include agents from all projects" short:"a"`
	Project string   `flag:"project" help:"Restrict to an explicit project path"`
	Query   string   `flag:"q" help:"Search session id, cwd, pid, surface, or health"`
}

func (PSOptions) GetName() string { return "ps [pid...]" }

// psScopePID marks a result as a PID inspection rather than a scan, which is
// what switches the renderer from the table to per-process detail blocks.
const psScopePID = "pid"

type PSResult struct {
	Source   string  `json:"source" pretty:"label=Source"`
	Scope    string  `json:"scope" pretty:"label=Scope"`
	Project  string  `json:"project,omitempty" pretty:"label=Project"`
	Total    int     `json:"total" pretty:"label=Total"`
	Live     int     `json:"live" pretty:"label=Live"`
	Active   int     `json:"active" pretty:"label=Active"`
	Alerts   int     `json:"alerts,omitempty" pretty:"label=Alerts"`
	Tokens   string  `json:"tokens,omitempty" pretty:"label=Tokens"`
	Cost     string  `json:"cost,omitempty" pretty:"label=Cost"`
	Sessions []PSRow `json:"sessions"`
}

// RunPS lists currently-active agent sessions. Unlike `sessions live` (which
// starts from on-disk history and overlays live processes), `ps` starts from the
// live process listing, matches hook and provider records to each process,
// then adds transcript, cmux and database facts.
//
// Given PIDs it inspects exactly those processes instead of scanning, and
// reports each one whether or not it is an agent: the caller named a process,
// so no source or project filter may exclude it, and a PID that is not running
// is an error rather than an empty result.
func RunPS(ctx context.Context, opts PSOptions) (PSResult, error) {
	pids, err := parsePSPIDs(opts.PIDs)
	if err != nil {
		return PSResult{}, err
	}
	source, err := normalizeSessionSource(opts.Source)
	if err != nil {
		return PSResult{}, err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return PSResult{}, err
	}
	scope, projectRoot, _ := resolveSessionScope(cwd, opts.All, opts.Project)

	var processes []agentProcess
	if len(pids) > 0 {
		// An explicitly named PID outranks the scan's filters: the user asked
		// for that process, so neither its source nor its project can exclude it.
		scope, projectRoot = psScopePID, ""
		stopInspectPIDs := rpchttp.Track(ctx, "inspect-pids")
		processes, err = inspectSessionProcesses(ctx, pids)
		stopInspectPIDs()
	} else {
		stopDiscover := rpchttp.Track(ctx, "discover")
		processes, err = discoverSessionProcesses()
		stopDiscover()
	}
	if err != nil {
		return PSResult{}, err
	}
	if len(pids) == 0 {
		processes = filterProcessesBySource(processes, source)
	}

	stopInspect := rpchttp.Track(ctx, "inspect")
	if err := enrichProcessesFromOS(processes); err != nil {
		stopInspect()
		return PSResult{}, err
	}
	processes = filterAgentProcessesByProject(processes, projectRoot)
	enrichSurfacesFromCmux(processes)
	stopInspect()

	stopAugment := rpchttp.Track(ctx, "augment")
	records := make([]SessionRecord, 0, len(processes))
	for i := range processes {
		record := psRecord(ctx, processes[i])
		if sessionMatchesQuery(record, opts.Query) {
			records = append(records, record)
		}
	}
	stopAugment()

	sortPSRecords(records)
	unique := distinctPSRecords(records)
	summary := summarizeSessionDashboard(unique)
	if scope != psScopePID {
		records = unique
	}
	rows := make([]PSRow, len(records))
	for i, record := range records {
		rows[i] = PSRow{record}
	}

	return PSResult{
		Source:   source,
		Scope:    scope,
		Project:  projectResultValue(scope, projectRoot),
		Total:    len(records),
		Live:     summary.LiveSessions,
		Active:   summary.ActiveSessions,
		Alerts:   summary.AlertSessions,
		Tokens:   psSummaryTokens(summary),
		Cost:     psSummaryCost(summary),
		Sessions: rows,
	}, nil
}

// Scans list sessions, while explicit inspection must still show every PID.
// Count each provider session's usage once in either mode.
func distinctPSRecords(records []SessionRecord) []SessionRecord {
	seen := make(map[[2]string]bool)
	unique := make([]SessionRecord, 0, len(records))
	for _, record := range records {
		if record.Live != nil && record.Live.SessionID != "" {
			key := [2]string{record.Source, record.Live.SessionID}
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		unique = append(unique, record)
	}
	return unique
}

func psSummaryTokens(summary SessionDashboardWire) string {
	if summary.TotalTokens <= 0 {
		return ""
	}
	return api.HumanNumber(int64(summary.TotalTokens)).String()
}

func psSummaryCost(summary SessionDashboardWire) string {
	if summary.CostUSD <= 0 {
		return ""
	}
	return fmt.Sprintf("$%.2f", summary.CostUSD)
}

// parsePSPIDs turns the positional args into PIDs, rejecting anything that is
// not a usable process id rather than silently scanning instead.
func parsePSPIDs(args []string) ([]int, error) {
	pids := make([]int, 0, len(args))
	for _, arg := range args {
		trimmed := strings.TrimSpace(arg)
		if trimmed == "" {
			continue
		}
		pid, err := strconv.Atoi(trimmed)
		if err != nil {
			return nil, fmt.Errorf("invalid PID %q", arg)
		}
		if pid <= 0 {
			return nil, fmt.Errorf("PID must be positive, got %d", pid)
		}
		pids = append(pids, pid)
	}
	return pids, nil
}

func filterProcessesBySource(processes []agentProcess, source string) []agentProcess {
	if source == "all" {
		return processes
	}
	filtered := make([]agentProcess, 0, len(processes))
	for _, proc := range processes {
		if proc.Source == source {
			filtered = append(filtered, proc)
		}
	}
	return filtered
}

// Indirection points so RunPS can be tested without live processes.
var (
	discoverOpenSessionFiles = sessionprocess.OpenSessionFiles
	discoverCmuxSurfaces     = cmux.Surfaces
)

// enrichSurfacesFromCmux joins each process's CMUX surface id to cmux's own tree
// to attach the authoritative surface title and workspace identity. Best-effort:
// when cmux is not running the processes keep their env-derived surface only.
func enrichSurfacesFromCmux(processes []agentProcess) {
	surfaces, err := discoverCmuxSurfaces()
	if err != nil || len(surfaces) == 0 {
		return
	}
	for i := range processes {
		s := processes[i].Surface
		if s == nil || s.SurfaceID == "" {
			continue
		}
		enrichCmuxSurface(s, surfaces)
	}
}

func enrichCmuxSurface(surface *CmuxSurface, surfaces map[string]cmux.Surface) {
	if info, ok := surfaces[surface.SurfaceID]; ok {
		surface.WorkspaceID = info.WorkspaceID
		surface.SurfaceRef = info.Ref
		surface.Title = info.Title
		surface.Workspace = info.Workspace
	}
}

func declaredSessionID(p *agentProcess) string {
	id, _ := p.identityAgent().DeclaredIdentity()
	return id
}

// psRecord builds the session record for a live process, augmenting it with the
// database summary (tokens, cost, context, model) when its session is known,
// and falling back to a minimal synthetic record otherwise.
func psRecord(ctx context.Context, proc agentProcess) SessionRecord {
	if proc.SessionID != "" {
		if db, err := captainDB(ctx); err == nil {
			if overview, err := db.GetSessionOverviewByIdentity(ctx, proc.SessionID); err == nil {
				record := recordFromOverview(*overview)
				applyLiveProcess(&record, proc)
				return record
			}
		}
	}
	record := SessionRecord{
		Key:       fmt.Sprintf("live-%s-%d", proc.Source, proc.PID),
		ID:        psRecordID(proc),
		Source:    proc.Source,
		CWD:       proc.CWD,
		StartedAt: proc.StartedAt,
	}
	applyLiveProcess(&record, proc)
	return record
}

func psRecordID(proc agentProcess) string {
	if proc.SessionID != "" {
		return proc.SessionID
	}
	return fmt.Sprintf("pid:%d", proc.PID)
}

func applyLiveProcess(record *SessionRecord, proc agentProcess) {
	record.Live = proc.wire()
	record.Name = firstNonEmpty(proc.Name, record.Name)
	record.Title = firstNonEmpty(record.Name, proc.Title, record.Title)
	if record.CWD == "" {
		record.CWD = proc.CWD
	}
	if record.StartedAt == nil {
		record.StartedAt = proc.StartedAt
	}
	if record.EndedAt == nil {
		record.EndedAt = proc.LastActivity
	}
	record.Health = deriveSessionHealth(*record)
}

func sortPSRecords(records []SessionRecord) {
	sort.Slice(records, func(i, j int) bool {
		return psActivity(records[i]).After(psActivity(records[j]))
	})
}

func psActivity(record SessionRecord) time.Time {
	if record.Live != nil && record.Live.LastActivity != nil {
		return *record.Live.LastActivity
	}
	return sessionSortTime(record)
}
