// Package monitor is Captain's live session monitor: the single writer that
// keeps the native database current. Provider hooks (Claude Code lifecycle
// hooks, codex notify) are the primary real-time signal: they push exact
// session identity and transcript location the moment a session starts, makes
// progress, or ends. fsnotify tails live transcripts between hook events
// (debounced). Polling is demoted to two jobs: an adaptive ps poll that
// samples CPU/RAM and reaps vanished processes (crashes never emit
// SessionEnd), and a daily recon that backfills anything hooks missed plus
// database maintenance. Every read surface (dashboard, CLI, API) reads the
// database this monitor writes.
package monitor

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/flanksource/captain/migrations"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/commons/logger"
)

var log = logger.GetLogger("monitor")

// monitorLockNamespace/monitorLockKey ("CAPT", "MONI") serialize DB writers:
// exactly one monitor per Captain install writes at a time; others idle or no-op.
const (
	monitorLockNamespace int32 = 0x43415054
	monitorLockKey       int32 = 0x4d4f4e49
	monitorLockAppPrefix       = "captain-monitor:"
)

// monitorLockKeyFor is the install's lock key. Advisory locks cover the whole
// database, so an install outside the default schema gets a key of its own and
// does not wait for the one next to it.
func monitorLockKeyFor(schema string) int32 {
	if schema == migrations.DefaultSchema {
		return monitorLockKey
	}
	hash := fnv.New32a()
	_, _ = hash.Write([]byte(schema))
	return monitorLockKey ^ int32(hash.Sum32())
}

type Config struct {
	DB     *database.DB
	HostID string
	// ProcessInterval is the ps poll cadence while sessions are active
	// (default 5s): agent processes were seen or a hook event arrived within
	// activityWindow.
	ProcessInterval time.Duration
	// IdleProcessInterval is the relaxed ps poll cadence when no session
	// activity has been observed recently (default 60s) — the poll then only
	// serves as the stale-process reaper and hookless-session fallback.
	IdleProcessInterval time.Duration
	// Debounce delays transcript ingest after an fsnotify event (default 750ms).
	Debounce time.Duration
	// BackfillInterval is the recon cadence (default 24h): a full incremental
	// scan over every known transcript plus database maintenance, catching
	// whatever hooks and fsnotify missed.
	BackfillInterval time.Duration
	// ApprovalSweepInterval is how often pending tool approvals are checked
	// against their own expiry (default 1m), terminating the ones nobody can
	// answer any more. See approval_sweep.go.
	ApprovalSweepInterval time.Duration
	// DiscoverProcesses overrides ps-based agent-process discovery (tests).
	DiscoverProcesses func() ([]Process, error)
	// SessionStateDir holds captain-hook session state and inboxes (default
	// state.DefaultDir); ingest records read receipts there.
	SessionStateDir string
}

// activityWindow is how long after the last observed session activity (agent
// process seen, lifecycle hook received) the process poll stays on the fast cadence.
const activityWindow = 2 * time.Minute

type Monitor struct {
	cfg Config
	db  *database.DB

	mu      sync.Mutex
	tracked map[string]string // transcript path -> source kind, the live tail set

	hookEvents       chan HookEvent
	statusLineEvents chan HookEvent

	activityMu   sync.Mutex
	lastActivity time.Time

	maintenanceDue atomic.Bool

	// Monitor-lifetime, not ingestor-lifetime: an ingestor is built per run and
	// per hook batch, and the counters have to outlive all of them.
	ingest ingestMetrics

	// sessionIDs and samples spare the per-second hooks and the process poll
	// from re-reading and rewriting rows that have not changed.
	sessionIDs *sessionIDCache
	samples    processSamples

	readyOnce sync.Once
	ready     chan struct{}
}

func New(cfg Config) (*Monitor, error) {
	if cfg.DB == nil {
		return nil, errors.New("monitor requires a database")
	}
	if cfg.HostID == "" {
		cfg.HostID = "local"
	}
	if cfg.ProcessInterval <= 0 {
		cfg.ProcessInterval = 5 * time.Second
	}
	if cfg.IdleProcessInterval <= 0 {
		cfg.IdleProcessInterval = 60 * time.Second
	}
	if cfg.Debounce <= 0 {
		cfg.Debounce = 750 * time.Millisecond
	}
	if cfg.BackfillInterval <= 0 {
		cfg.BackfillInterval = 24 * time.Hour
	}
	if cfg.ApprovalSweepInterval <= 0 {
		cfg.ApprovalSweepInterval = defaultApprovalSweepInterval
	}
	if cfg.DiscoverProcesses == nil {
		cfg.DiscoverProcesses = discoverAgentProcesses
	}
	return &Monitor{
		cfg: cfg, db: cfg.DB, tracked: map[string]string{},
		hookEvents:       make(chan HookEvent, 128),
		statusLineEvents: make(chan HookEvent, 128),
		sessionIDs:       newSessionIDCache(sessionIDCacheSize),
		ready:            make(chan struct{}),
	}, nil
}

// noteActivity records session activity: an agent process observed by the
// poll or a lifecycle hook. It keeps the process poll on the fast cadence.
func (m *Monitor) noteActivity(at time.Time) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	m.activityMu.Lock()
	if at.After(m.lastActivity) {
		m.lastActivity = at
	}
	m.activityMu.Unlock()
}

func (m *Monitor) idle() bool {
	m.activityMu.Lock()
	defer m.activityMu.Unlock()
	return time.Since(m.lastActivity) > activityWindow
}

// nextPollInterval picks the process poll cadence: fast while session
// activity was observed within activityWindow, relaxed otherwise.
func (m *Monitor) nextPollInterval() time.Duration {
	if m.idle() {
		return m.cfg.IdleProcessInterval
	}
	return m.cfg.ProcessInterval
}

// Ready is closed after the first process reconciliation attempt, or as soon
// as Run confirms that another monitor already owns the writer lock. Callers
// can use it as a lightweight startup barrier without waiting for historical
// backfill.
func (m *Monitor) Ready() <-chan struct{} { return m.ready }

func (m *Monitor) markReady() {
	if m == nil || m.ready == nil {
		return
	}
	m.readyOnce.Do(func() { close(m.ready) })
}

// TrackTranscript adds a transcript to the live tail set before its session is
// discoverable via ps — e.g. immediately after captain launches a prompt run.
func (m *Monitor) TrackTranscript(path, source string) {
	if path == "" {
		return
	}
	if source == "" {
		source = "claude"
	}
	m.mu.Lock()
	m.tracked[path] = source
	m.mu.Unlock()
}

func (m *Monitor) trackedPaths() map[string]string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]string, len(m.tracked))
	for path, source := range m.tracked {
		out[path] = source
	}
	return out
}

func (m *Monitor) untrackTranscript(path string) {
	m.mu.Lock()
	delete(m.tracked, path)
	m.mu.Unlock()
	activeWatchers.mu.Lock()
	defer activeWatchers.mu.Unlock()
	for watcher := range activeWatchers.set {
		if watcher.monitor == m {
			watcher.untrack(path)
		}
	}
}

// Run acquires the single-writer advisory lock and drives the three loops:
// process polling, fsnotify tailing, and periodic incremental backfill. When
// another monitor holds the lock, Run keeps retrying the lock instead of
// double-writing, so a serve restart takes over cleanly.
func (m *Monitor) Run(ctx context.Context) error {
	defer m.markReady()
	for {
		conn, holderPID, err := m.tryAcquireWriterLock(ctx)
		if err != nil {
			return err
		}
		if conn != nil {
			runErr := m.runLocked(ctx, conn)
			if err := releaseWriterLock(conn); err != nil {
				return err
			}
			if ctx.Err() != nil {
				return nil
			}
			if runErr != nil {
				return runErr
			}
			continue
		}
		m.markReady()
		log.Infof("another Captain monitor (PID %d) holds the writer lock; standing by", holderPID)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(m.cfg.ProcessInterval * 4):
		}
	}
}

func (m *Monitor) runLocked(ctx context.Context, lock *sql.Conn) error {
	runCtx, cancel := context.WithCancel(ctx)
	ingestor := newIngestor(m)
	watcher, err := newTranscriptWatcher(m, ingestor)
	if err != nil {
		cancel()
		return err
	}
	defer watcher.close()
	// Another monitor may have held the lock since this one last wrote, so the
	// remembered samples no longer describe the rows.
	m.samples.reset()

	// Arm live transcript directories before the historical scan. Backfill can
	// take minutes on a cold database; it must never prevent fsnotify events or
	// process polling from keeping a newly launched session current.
	if err := m.pollProcesses(runCtx, watcher); err != nil {
		log.Warnf("process poll: %v", err)
	}
	m.markReady()

	backfillRequests := make(chan struct{}, 1)
	var backfillWG sync.WaitGroup
	// The writer completes the UNLOGGED overviews a PostgreSQL restart
	// truncated; it is the one process every Captain host runs. A full rebuild
	// reads every message on a cold cache, so it runs beside the live loops
	// instead of holding up startup; writes keep the sessions they touch current.
	backfillWG.Add(1)
	go func() {
		defer backfillWG.Done()
		recoverOverviews(runCtx, m.db.EnsureOverviews)
	}()
	backfillWG.Add(1)
	go func() {
		defer backfillWG.Done()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-backfillRequests:
				m.backfill(runCtx, ingestor)
				if m.maintenanceDue.CompareAndSwap(true, false) {
					m.maintain(runCtx)
				}
			}
		}
	}()
	backfillWG.Add(1)
	go func() {
		defer backfillWG.Done()
		m.syncAmpThreads(runCtx, ingestor)
	}()
	backfillWG.Add(1)
	go func() {
		defer backfillWG.Done()
		m.followCodexTitles(runCtx)
	}()
	defer func() {
		cancel()
		backfillWG.Wait()
	}()
	requestBackfill(backfillRequests)

	processTicker := time.NewTicker(m.nextPollInterval())
	backfillTicker := time.NewTicker(m.cfg.BackfillInterval)
	approvalTicker := time.NewTicker(m.cfg.ApprovalSweepInterval)
	defer processTicker.Stop()
	defer backfillTicker.Stop()
	defer approvalTicker.Stop()
	// A host that restarted after dying mid-run left its runs unsettled; they
	// hold their sessions until reclaimed, so reclaim them now, not a minute in.
	m.reclaimOrphanedRuns(runCtx)

	for {
		select {
		case <-runCtx.Done():
			return nil
		case <-processTicker.C:
			if err := m.pollProcesses(runCtx, watcher); err != nil {
				log.Warnf("process poll: %v", err)
			}
			processTicker.Reset(m.nextPollInterval())
		case ev := <-m.hookEvents:
			// A hook after an idle stretch snaps the poll back to the fast
			// cadence; during sustained activity the ticker is left alone so
			// frequent events cannot starve the reaper.
			wasIdle := m.idle()
			m.handleHookEvent(runCtx, watcher, ingestor, ev)
			if wasIdle {
				processTicker.Reset(m.cfg.ProcessInterval)
			}
		case ev := <-m.statusLineEvents:
			m.handleHookEvent(runCtx, watcher, ingestor, ev)
		case <-backfillTicker.C:
			m.maintenanceDue.Store(true)
			requestBackfill(backfillRequests)
		case <-approvalTicker.C:
			m.reclaimOrphanedRuns(runCtx)
			m.sweepApprovals(runCtx)
		case event, ok := <-watcher.events():
			if !ok {
				return errors.New("transcript watcher closed unexpectedly")
			}
			watcher.handle(runCtx, event)
		case err, ok := <-watcher.errors():
			if ok && err != nil {
				log.Warnf("transcript watcher: %v", err)
			}
		}
	}
}

func recoverOverviews(ctx context.Context, ensure func(context.Context) error) {
	for ctx.Err() == nil {
		err := ensure(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Errorf("complete Captain overviews after crash recovery: %v", err)
		timer := time.NewTimer(time.Minute)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// requestBackfill coalesces scan requests while one scan is already running.
// The worker remains the sole backfill caller, while the monitor event loop is
// free to service live transcript writes and process polls.
func requestBackfill(requests chan<- struct{}) {
	select {
	case requests <- struct{}{}:
	default:
	}
}

// tryAcquireWriterLock takes the monitor advisory lock on a dedicated
// connection so it is held for the monitor's lifetime, not a pooled statement.
// The connection is labeled before the lock is tried, so whoever holds the lock
// is always identifiable; it is therefore never handed back to the pool (see
// releaseWriterLock), whether it won the lock or only probed for the holder.
func (m *Monitor) tryAcquireWriterLock(ctx context.Context) (*sql.Conn, int, error) {
	sqlDB, err := m.db.Gorm().DB()
	if err != nil {
		return nil, 0, fmt.Errorf("access Captain SQL pool: %w", err)
	}
	conn, err := sqlDB.Conn(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("open Captain monitor lock connection: %w", err)
	}
	if _, err := conn.ExecContext(ctx, "SELECT set_config('application_name', $1, false)",
		fmt.Sprintf("%s%d", monitorLockAppPrefix, os.Getpid())); err != nil {
		return nil, 0, errors.Join(fmt.Errorf("register Captain monitor lock owner: %w", err), releaseWriterLock(conn))
	}
	lockKey := monitorLockKeyFor(m.db.Schema())
	for {
		var acquired bool
		if err := conn.QueryRowContext(ctx, "SELECT pg_try_advisory_lock($1, $2)",
			monitorLockNamespace, lockKey).Scan(&acquired); err != nil {
			return nil, 0, errors.Join(fmt.Errorf("acquire Captain monitor lock: %w", err), releaseWriterLock(conn))
		}
		if acquired {
			return conn, 0, nil
		}

		holderPID, err := queryMonitorLockHolderPID(ctx, conn, lockKey)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err := errors.Join(err, releaseWriterLock(conn)); err != nil {
			return nil, 0, err
		}
		return nil, holderPID, nil
	}
}

// releaseWriterLock closes the dedicated lock connection's backend instead of
// returning it to the pool. Its session state must not leak into pooled work:
// the session-level advisory lock while held, and the captain-monitor
// application_name that would mislabel an ordinary connection in
// pg_stat_activity. Ending the backend drops both. database/sql discards a
// connection, rather than pooling it, when Raw reports driver.ErrBadConn.
func releaseWriterLock(conn *sql.Conn) error {
	err := conn.Raw(func(any) error { return driver.ErrBadConn })
	if errors.Is(err, driver.ErrBadConn) {
		return nil
	}
	if err == nil {
		return errors.New("discard Captain monitor lock connection: the pool kept it")
	}
	return fmt.Errorf("discard Captain monitor lock connection: %w", err)
}

func queryMonitorLockHolderPID(ctx context.Context, conn *sql.Conn, lockKey int32) (int, error) {
	var applicationName string
	err := conn.QueryRowContext(ctx, `
		SELECT activity.application_name
		FROM pg_catalog.pg_locks AS lock
		JOIN pg_catalog.pg_stat_activity AS activity ON activity.pid = lock.pid
		WHERE lock.locktype = 'advisory'
		  AND lock.database = (
			SELECT oid FROM pg_catalog.pg_database WHERE datname = current_database()
		  )
		  AND lock.classid = $1::oid
		  AND lock.objid = $2::oid
		  AND lock.objsubid = 2
		  AND lock.granted
		LIMIT 1`, monitorLockNamespace, lockKey).Scan(&applicationName)
	if err != nil {
		return 0, fmt.Errorf("identify Captain monitor lock owner: %w", err)
	}
	value, ok := strings.CutPrefix(applicationName, monitorLockAppPrefix)
	if !ok {
		return 0, fmt.Errorf("captain monitor lock owner has unexpected application name %q", applicationName)
	}
	holderPID, err := strconv.Atoi(value)
	if err != nil || holderPID <= 0 {
		return 0, fmt.Errorf("captain monitor lock owner has invalid PID in application name %q", applicationName)
	}
	return holderPID, nil
}
