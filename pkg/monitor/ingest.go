package monitor

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
)

// parserVersion invalidates every ingested transcript when the parsing or
// mapping logic changes shape.
const parserVersion = 9

type codexCheckpoint struct {
	parser      *history.CodexParser
	accumulator *session.CodexAccumulator
	offset      int64
	observed    os.FileInfo
	identity    string
	hasUses     bool
}

type codexPreparation struct {
	checkpoint *codexCheckpoint
	session    *session.Session
	offset     int64
	resetMark  bool
}

// ingestor turns changed transcript files into native database rows, skipping
// files whose recorded mtime/size/parser version still match the disk state.
type ingestor struct {
	monitor *Monitor
	db      *database.DB
	// requeue schedules another pass when a descriptor-bounded parse observes
	// that the path changed again before its database write completed.
	requeue func(ctx context.Context, source, path string)

	mu          sync.Mutex
	sources     map[string]database.SessionSourceState
	codex       map[string]*codexCheckpoint
	ingestLocks sync.Map // transcript path -> *sync.Mutex
}

func newIngestor(m *Monitor) *ingestor {
	return &ingestor{
		monitor: m, db: m.db,
		sources: map[string]database.SessionSourceState{}, codex: map[string]*codexCheckpoint{},
	}
}

func (ing *ingestor) refreshSourceStates(ctx context.Context) error {
	ing.mu.Lock()
	defer ing.mu.Unlock()
	sources, err := ing.db.ListSessionSources(ctx)
	if err != nil {
		return err
	}
	ing.sources = sources
	return nil
}

func (ing *ingestor) sourceState(path string) (database.SessionSourceState, bool) {
	ing.mu.Lock()
	defer ing.mu.Unlock()
	state, ok := ing.sources[path]
	return state, ok
}

func (ing *ingestor) backfillSince() time.Time {
	ing.mu.Lock()
	defer ing.mu.Unlock()
	return backfillSince(ing.sources)
}

func (ing *ingestor) recordSourceState(state database.SessionSourceState) {
	ing.mu.Lock()
	ing.sources[state.Path] = state
	ing.mu.Unlock()
}

func (ing *ingestor) prepareCodexCheckpoint(path string, info os.FileInfo) (*codexCheckpoint, bool) {
	ing.mu.Lock()
	defer ing.mu.Unlock()
	checkpoint := ing.codex[path]
	if checkpoint == nil {
		return &codexCheckpoint{
			parser: history.NewCodexParser(), accumulator: session.NewCodexAccumulator(path),
		}, false
	}
	state, ok := ing.sources[path]
	valid := checkpoint.parser != nil && checkpoint.accumulator != nil && checkpoint.observed != nil &&
		ok && state.ParserVersion == parserVersion &&
		state.ByteOffset == checkpoint.offset && state.ObservedSize == checkpoint.observed.Size() &&
		state.SourceIdentity == checkpoint.identity && checkpoint.offset >= 0 && checkpoint.offset <= info.Size() &&
		os.SameFile(checkpoint.observed, info) && info.Size() >= checkpoint.observed.Size()
	if valid && info.Size() == checkpoint.observed.Size() {
		valid = observedModTime(info).Equal(observedModTime(checkpoint.observed))
	}
	if valid {
		return checkpoint, false
	}
	delete(ing.codex, path)
	return &codexCheckpoint{
		parser: history.NewCodexParser(), accumulator: session.NewCodexAccumulator(path),
	}, true
}

func (ing *ingestor) commitCodexCheckpoint(path string, preparation *codexPreparation, info os.FileInfo, identity string) {
	checkpoint := preparation.checkpoint
	checkpoint.offset = preparation.offset
	checkpoint.observed = info
	checkpoint.identity = identity
	ing.mu.Lock()
	ing.codex[path] = checkpoint
	ing.mu.Unlock()
}

func (ing *ingestor) dropCodexCheckpoint(path string) {
	ing.mu.Lock()
	delete(ing.codex, path)
	ing.mu.Unlock()
}

// resumeAfter returns the highest message sequence a previous pass already
// persisted for a transcript. Transcripts are append-only, so one appended line
// would otherwise re-submit every message in the file — millions of insert
// round-trips to write a handful of rows.
//
// The mark is void whenever the stored rows cannot be trusted to match what the
// current parser would produce: a parser-version bump changes the mapping, and
// a file that shrank was rewritten rather than appended to. Both fall back to a
// full replay, which is idempotent.
func (ing *ingestor) resumeAfter(path string, info os.FileInfo) int64 {
	state, ok := ing.sourceState(path)
	if !ok || state.ParserVersion != parserVersion || info.Size() < state.ObservedSize {
		return 0
	}
	if info.Size() == state.ObservedSize && state.ObservedModTime != nil &&
		!state.ObservedModTime.Equal(observedModTime(info)) {
		return 0
	}
	mark, err := strconv.ParseInt(state.LastEventKey, 10, 64)
	if err != nil || mark < 0 {
		return 0
	}
	return mark
}

// highWaterMark drops the messages a previous pass already wrote and returns the
// mark to record for the next one. Turns are deliberately left whole: they carry
// running aggregates over the entire file, so the newest turn's totals change on
// every append and there are few enough of them to re-upsert in one batch.
//
// The mark never advances past a provisional row. A tool call parsed before its
// result was written, or a reasoning span still open at EOF, is correct only
// until the next append; sealing it behind the mark meant the completed row was
// dropped on the following pass and the truncated one stood forever.
func highWaterMark(input *database.IngestTranscriptInput, previous int64) int64 {
	ceiling := int64(-1)
	for _, message := range input.Messages {
		if message.Provisional && (ceiling < 0 || message.Sequence < ceiling) {
			ceiling = message.Sequence
		}
	}

	mark := previous
	fresh := input.Messages[:0]
	for _, message := range input.Messages {
		if message.Sequence > mark && (ceiling < 0 || message.Sequence < ceiling) {
			mark = message.Sequence
		}
		if message.Sequence > previous {
			fresh = append(fresh, message)
		}
	}
	input.Messages = fresh
	return mark
}

// observedModTime is a file's mtime at the precision the bookkeeping column can
// actually hold. APFS reports nanoseconds, timestamptz stores microseconds, so
// comparing a raw stat against a value that has been through the database is a
// comparison that can never succeed: needsIngest returned true for every file
// on every pass, and the whole skip mechanism was inert.
func observedModTime(info os.FileInfo) time.Time {
	return info.ModTime().UTC().Truncate(time.Microsecond)
}

// needsIngest compares the on-disk stat with the recorded bookkeeping.
func (ing *ingestor) needsIngest(path string, info os.FileInfo) bool {
	state, ok := ing.sourceState(path)
	if !ok {
		return true
	}
	return state.ParserVersion != parserVersion ||
		state.ObservedSize != info.Size() ||
		state.ObservedModTime == nil ||
		!state.ObservedModTime.Equal(observedModTime(info))
}

// ingestFile parses one transcript and persists it. Claude sub-agent files are
// child sessions of the root transcript's session.
func (ing *ingestor) ingestFile(ctx context.Context, source, path string) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return fmt.Errorf("resolve %s transcript path: %w", source, err)
	}
	root, err := hookTranscriptRootOf(source, path)
	if err != nil {
		return err
	}
	if root == "" {
		return fmt.Errorf("transcript path %s is outside every %s session root", path, source)
	}
	rootFS, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("open %s transcript root: %w", source, err)
	}
	defer rootFS.Close()
	relativePath, err := filepath.Rel(root, path)
	if err != nil {
		return fmt.Errorf("resolve %s transcript relative path: %w", source, err)
	}

	lockValue, _ := ing.ingestLocks.LoadOrStore(path, &sync.Mutex{})
	pathLock := lockValue.(*sync.Mutex)
	pathLock.Lock()
	defer pathLock.Unlock()

	// Claude Code links a resumed session's sub-agent transcripts to the original
	// session's files. The target is ingested under its own path; following the
	// link would file the same agent under a second parent.
	if linkInfo, err := rootFS.Lstat(relativePath); err == nil && linkInfo.Mode()&os.ModeSymlink != 0 {
		ing.monitor.untrackTranscript(path)
		return nil
	}

	var codexFile *os.File
	var info os.FileInfo
	if source == "codex" {
		codexFile, err = rootFS.Open(relativePath)
		if err == nil {
			defer codexFile.Close()
			info, err = codexFile.Stat()
		}
	} else {
		info, err = rootFS.Stat(relativePath)
	}
	if err != nil {
		if os.IsNotExist(err) {
			ing.dropCodexCheckpoint(path)
			ing.monitor.untrackTranscript(path)
			return nil
		}
		return err
	}
	if !ing.needsIngest(path, info) {
		return nil
	}
	var input database.IngestTranscriptInput
	var codex *codexPreparation
	switch source {
	case "claude":
		input, err = claudeIngestInput(ctx, ing.db, ing.monitor.cfg.HostID, path)
	case api.TranscriptSourceAPI:
		input, err = apiIngestInput(path)
	case api.TranscriptSourceAmp:
		input, err = ampIngestInput(path)
	case "codex":
		var ignored bool
		input, codex, ignored, err = ing.incrementalCodexIngestInput(codexFile, path, info)
		if ignored {
			ing.dropCodexCheckpoint(path)
			return nil
		}
	default:
		return fmt.Errorf("unknown transcript source %q for %s", source, path)
	}
	if err != nil {
		if source == "codex" {
			ing.dropCodexCheckpoint(path)
		}
		return err
	}
	if codex != nil {
		if err := linkCodexFork(ctx, ing.db, ing.monitor.cfg.HostID, &input, codex.session); err != nil {
			ing.dropCodexCheckpoint(path)
			return err
		}
	}
	stampSource(&input, ing.monitor.cfg.HostID, source, path, info)
	if codex != nil {
		input.Source.ByteOffset = codex.offset
	}

	metrics := &ing.monitor.ingest
	metrics.messagesParsed.Add(int64(len(input.Messages)))
	previous := ing.resumeAfter(path, info)
	if codex != nil && codex.resetMark {
		previous = 0
	}
	if state, ok := ing.sourceState(path); ok && state.SourceIdentity != "" &&
		state.SourceIdentity != input.Source.SourceIdentity {
		previous = 0
	}
	input.Source.LastEventKey = strconv.FormatInt(highWaterMark(&input, previous), 10)
	metrics.messagesOffered.Add(int64(len(input.Messages)))
	metrics.filesIngested.Add(1)

	writeStart := time.Now()
	persisted, err := ing.db.IngestTranscript(ctx, input)
	metrics.writeNanos.Add(int64(time.Since(writeStart)))
	if err != nil {
		if codex != nil {
			ing.dropCodexCheckpoint(path)
		}
		return err
	}
	ing.recordReceipts(persisted.ProviderSessionID, input.Messages)
	modTime := input.Source.ObservedModTime
	ing.recordSourceState(database.SessionSourceState{
		SessionID: persisted.ID, SourceKind: source, Path: path, SourceIdentity: input.Source.SourceIdentity,
		ParserVersion: parserVersion,
		ByteOffset:    input.Source.ByteOffset, ObservedSize: input.Source.ObservedSize, ObservedModTime: &modTime,
		LastEventKey: input.Source.LastEventKey,
	})
	if codex != nil {
		ing.commitCodexCheckpoint(path, codex, info, input.Source.SourceIdentity)
		if ing.requeue != nil {
			latest, statErr := rootFS.Stat(relativePath)
			if statErr == nil && (!os.SameFile(info, latest) || latest.Size() != info.Size() ||
				!observedModTime(latest).Equal(observedModTime(info))) {
				ing.requeue(ctx, source, path)
			}
		}
	}
	return nil
}

// BuildIngestInput parses the transcript at path, wherever it is stored, into
// what database.IngestTranscript files: for a host that receives transcripts
// from agents that ran on another machine, rather than one this monitor finds
// under the agents' own session roots. Every message in the file is offered, so
// ingesting a re-uploaded, longer copy files only what was appended. source is
// claude, codex or api; hostID names the host the sessions are filed under.
func BuildIngestInput(ctx context.Context, db *database.DB, hostID, source, path string) (database.IngestTranscriptInput, error) {
	info, err := os.Stat(path)
	if err != nil {
		return database.IngestTranscriptInput{}, fmt.Errorf("read %s transcript %s: %w", source, path, err)
	}
	var input database.IngestTranscriptInput
	switch source {
	case "claude":
		input, err = claudeIngestInput(ctx, db, hostID, path)
	case api.TranscriptSourceAPI:
		input, err = apiIngestInput(path)
	case api.TranscriptSourceAmp:
		input, err = ampIngestInput(path)
	case "codex":
		var s *session.Session
		if input, s, err = codexIngestInput(path); err == nil {
			err = linkCodexFork(ctx, db, hostID, &input, s)
		}
	default:
		return database.IngestTranscriptInput{}, fmt.Errorf("unknown transcript source %q for %s; want claude, codex, api or amp", source, path)
	}
	if err != nil {
		return database.IngestTranscriptInput{}, fmt.Errorf("read %s transcript %s: %w", source, path, err)
	}
	stampSource(&input, hostID, source, path, info)
	input.Source.LastEventKey = strconv.FormatInt(highWaterMark(&input, 0), 10)
	return input, nil
}

// stampSource records which host filed the transcript and the file it was read
// from, as of the stat the ingest read it at.
func stampSource(input *database.IngestTranscriptInput, hostID, source, path string, info os.FileInfo) {
	input.Session.HostID = hostID
	input.Source.SourceKind = source
	input.Source.Path = path
	input.Source.ParserVersion = parserVersion
	input.Source.ObservedSize = info.Size()
	input.Source.ByteOffset = info.Size()
	input.Source.ObservedModTime = observedModTime(info)
}

// linkCodexFork files a forked Codex thread under the thread it forked from,
// with the subagent's own type and description.
func linkCodexFork(ctx context.Context, db *database.DB, hostID string, input *database.IngestTranscriptInput, s *session.Session) error {
	if s == nil || s.ForkedFrom == "" {
		return nil
	}
	parent, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
		ProviderSessionID: s.ForkedFrom, Source: "codex", HostID: hostID,
	})
	if err != nil {
		return err
	}
	input.Session.ParentSessionID = &parent.ID
	if s.Root != nil {
		input.Session.AgentType = s.Root.Type
		input.Session.Description = s.Root.Desc
	}
	return nil
}

func claudeIngestInput(ctx context.Context, db *database.DB, hostID, path string) (database.IngestTranscriptInput, error) {
	// Source lines are file-local. Read and persist each sub-agent transcript
	// as its own child session so its sequences cannot collide with the root's.
	s, info, err := session.BuildTranscriptFile(path)
	if err != nil {
		return database.IngestTranscriptInput{}, err
	}
	input := unifiedIngestInput(s, "claude", transcriptSequence)
	input.Source.SourceIdentity = info.RootSessionID
	if info.IsAgent {
		root, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: info.RootSessionID, Source: "claude", HostID: hostID,
		})
		if err != nil {
			return database.IngestTranscriptInput{}, err
		}
		input.Session.ProviderSessionID = info.AgentID
		input.Session.ParentSessionID = &root.ID
		input.Session.AgentType = info.AgentType
		input.Session.Description = info.AgentDesc
		input.Session.Path = path
	} else {
		input.Session.ProviderSessionID = info.RootSessionID
	}
	return input, nil
}

// apiIngestInput reads the transcript Captain wrote for an API-mode run. It is
// in Claude Code's format, so the Claude parser reads it; unlike an agent's log
// it does say which mode ran, and each call's provider follows from its model.
func apiIngestInput(path string) (database.IngestTranscriptInput, error) {
	s, info, err := session.BuildTranscriptFile(path)
	if err != nil {
		return database.IngestTranscriptInput{}, err
	}
	input := unifiedIngestInput(s, api.TranscriptSourceAPI, transcriptSequence)
	input.Session.ProviderSessionID = info.RootSessionID
	input.Source.SourceIdentity = info.RootSessionID
	for i := range input.Turns {
		call := input.Turns[i].Call
		// The watcher can read the transcript mid-run, before the model's reply
		// lands: that turn has made no call yet.
		if call == nil {
			continue
		}
		call.Mode = string(api.ModeAPI)
		provider, err := api.ProviderFor(call.Model)
		if err != nil {
			return database.IngestTranscriptInput{}, fmt.Errorf("api transcript %s turn %d: %w", path, input.Turns[i].Index, err)
		}
		call.Provider = provider.Name
	}
	return input, nil
}

// ampIngestInput reads the transcript Captain mirrored from an Amp thread. Amp
// runs models from several providers, so each call's provider follows from its
// model; a model Captain does not know leaves the provider unset.
func ampIngestInput(path string) (database.IngestTranscriptInput, error) {
	s, info, err := session.BuildTranscriptFile(path)
	if err != nil {
		return database.IngestTranscriptInput{}, err
	}
	input := unifiedIngestInput(s, api.TranscriptSourceAmp, transcriptSequence)
	input.Session.ProviderSessionID = info.RootSessionID
	input.Source.SourceIdentity = info.RootSessionID
	for i := range input.Turns {
		if call := input.Turns[i].Call; call != nil {
			call.Mode = string(api.ModeAgent)
			if provider, err := api.ProviderFor(call.Model); err == nil {
				call.Provider = provider.Name
			}
		}
	}
	return input, nil
}

func (ing *ingestor) incrementalCodexIngestInput(file *os.File, path string, info os.FileInfo) (
	database.IngestTranscriptInput, *codexPreparation, bool, error,
) {
	checkpoint, resetMark := ing.prepareCodexCheckpoint(path, info)
	settled, offset, err := consumeCodexSuffix(file, checkpoint.offset, info.Size(), checkpoint.parser)
	if err != nil {
		return database.IngestTranscriptInput{}, nil, false, err
	}
	preparation := &codexPreparation{checkpoint: checkpoint, offset: offset, resetMark: resetMark}
	if checkpoint.parser.Ignored() {
		return database.IngestTranscriptInput{}, preparation, true, nil
	}
	provisional := checkpoint.parser.Snapshot()
	if len(settled) > 0 || len(provisional) > 0 {
		checkpoint.hasUses = true
	}
	if !checkpoint.hasUses {
		return database.IngestTranscriptInput{}, preparation, false,
			fmt.Errorf("codex transcript %s is not parseable", path)
	}
	checkpoint.accumulator.Add(checkpoint.parser.SessionInfo(), settled)
	s := checkpoint.accumulator.Project(provisional)
	if strings.TrimSpace(s.ID) == "" {
		return database.IngestTranscriptInput{}, preparation, false,
			fmt.Errorf("codex transcript %s has no session identity", path)
	}
	input := unifiedIngestInput(s, "codex", transcriptSequence)
	input.Session.ProviderSessionID = s.ID
	input.Source.SourceIdentity = s.ID
	preparation.session = s
	return input, preparation, false, nil
}

// consumeCodexSuffix parses only complete newline-terminated records inside the
// descriptor snapshot [offset, size]. A partial final record leaves the cursor
// before it so the next append re-reads the complete JSON value.
func consumeCodexSuffix(file *os.File, offset, size int64, parser *history.CodexParser) ([]history.ToolUse, int64, error) {
	if file == nil || parser == nil || offset < 0 || offset > size {
		return nil, offset, fmt.Errorf("invalid Codex parser checkpoint %d for file size %d", offset, size)
	}
	reader := bufio.NewReader(io.NewSectionReader(file, offset, size-offset))
	position := offset
	var uses []history.ToolUse
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, position, err
		}
		position += int64(len(line))
		uses = append(uses, parser.ConsumeLine(line)...)
	}
	return uses, position, nil
}

func codexIngestInput(path string) (database.IngestTranscriptInput, *session.Session, error) {
	sessions := session.BuildCodex([]string{path})
	if len(sessions) == 0 {
		return database.IngestTranscriptInput{}, nil, fmt.Errorf("codex transcript %s is not parseable", path)
	}
	s := sessions[0]
	input := unifiedIngestInput(s, "codex", transcriptSequence)
	input.Session.ProviderSessionID = s.ID
	input.Source.SourceIdentity = s.ID
	return input, s, nil
}

// transcriptSequence keys messages by their transcript line: stable across
// re-parses and the seek reference the UI uses against the raw file. Codex used
// to key on the message's ordinal in the freshly parsed slice instead, so a
// single collapsed reasoning span shifting by one renumbered the rest of the
// file and the high-water mark discarded every renumbered row.
func transcriptSequence(m session.Message, _ int) int64 { return m.SourceLine }

// transcriptProvider maps a transcript's writing agent onto the provider whose
// models it billed. It answers the provider axis only — see unifiedIngestInput.
func transcriptProvider(source string) string {
	for _, p := range api.Providers() {
		if p.AgentName == source {
			return p.Name
		}
	}
	return ""
}

// unifiedIngestInput maps the unified session model onto the native ingest
// batch: turns become turn rows with one aggregate model call each, and
// conversational messages become message rows keyed by sequence.
// unifiedIngestInput builds the ingest payload from one transcript. source is
// the agent that WROTE the transcript ("claude"/"codex"), which names the
// provider but never the mode: a transcript looks identical whether the agent ran
// under the cli, the agent SDK, or cmux. Model calls ingested here therefore
// record a provider and leave mode unset, rather than inventing one.
func unifiedIngestInput(s *session.Session, source string, sequence func(session.Message, int) int64) database.IngestTranscriptInput {
	input := database.IngestTranscriptInput{
		Session: database.IngestSessionInput{
			Source: source, Path: s.HistoryFile, Project: s.Project, CWD: s.CWD,
			Title: s.Title, InitialPrompt: s.InitialPrompt, Slug: s.Slug, CLIVersion: s.Version,
			StartedAt: s.StartedAt, LastActivityAt: s.EndedAt,
			Git:      gitMetadata(s),
			Metadata: sessionMetadata(s),
		},
	}
	turnIndexByID := map[string]int{}
	for _, turn := range s.Turns {
		turnIndexByID[turn.ID] = turn.Index
		ingestTurn := database.IngestTurn{
			Index: turn.Index, ProviderTurnID: turn.ID, Status: database.TurnStatusEnded,
			StopReason: turn.StopReason, StartedAt: turn.StartedAt, EndedAt: turn.EndedAt,
			Call: &database.IngestModelCall{
				Model: turn.Model, Provider: transcriptProvider(source), Effort: turn.ReasoningEffort,
				InputTokens:  int64(turn.Usage.InputTokens),
				OutputTokens: int64(turn.Usage.OutputTokens), ReasoningTokens: int64(turn.Usage.ReasoningTokens),
				CacheReadTokens: int64(turn.Usage.CacheReadTokens), CacheWriteTokens: int64(turn.Usage.CacheWriteTokens),
				InputCost: turn.Cost.InputCost, OutputCost: turn.Cost.OutputCost, ReasoningCost: turn.Cost.ReasoningCost,
				CacheReadCost: turn.Cost.CacheReadCost, CacheWriteCost: turn.Cost.CacheWriteCost,
				Currency:  "USD",
				StartedAt: turn.StartedAt, EndedAt: turn.EndedAt,
			},
		}
		if turn.Context != nil {
			ingestTurn.Call.ContextTokens = int64(turn.Context.UsedTokens)
			ingestTurn.Call.ContextWindowTokens = int64(turn.Context.WindowTokens)
			ingestTurn.Call.ContextFreePercent = &turn.Context.FreePercent
		}
		// A turn that names no model and used no tokens made no model call — e.g.
		// one whose only reply is Claude Code's placeholder for a failed request.
		if turn.Model == "" && turn.Usage.TotalTokens() == 0 {
			ingestTurn.Call = nil
		}
		input.Turns = append(input.Turns, ingestTurn)
	}
	seen := map[int64]bool{}
	for i, m := range s.Messages {
		if !session.IsConversationalMessage(m) {
			continue
		}
		seq := sequence(m, i)
		if seq <= 0 || seen[seq] {
			continue
		}
		seen[seq] = true
		parts, err := json.Marshal(m.Parts)
		if err != nil {
			continue
		}
		message := database.IngestMessage{
			Sequence: seq, ProviderMessageID: m.ID, Role: m.Role, PartsJSON: parts, SourceLine: m.SourceLine,
			Provisional: m.Provisional,
		}
		if m.Provenance != nil {
			message.OccurredAt = m.Provenance.Timestamp
		}
		if index, ok := turnIndexByID[m.TurnID]; ok && m.TurnID != "" {
			turnIndex := index
			message.TurnIndex = &turnIndex
		}
		input.Messages = append(input.Messages, message)
	}
	return input
}

func gitMetadata(s *session.Session) map[string]any {
	if s.Git.Branch == "" && s.Git.Commit == "" && s.Git.Worktree == "" {
		return nil
	}
	git := map[string]any{}
	if s.Git.Branch != "" {
		git["branch"] = s.Git.Branch
	}
	if s.Git.Commit != "" {
		git["commit"] = s.Git.Commit
	}
	if s.Git.Worktree != "" {
		git["worktree"] = s.Git.Worktree
	}
	return git
}

// sessionMetadata is the monitor-owned dashboard projection that is not
// derivable from turn/message rows: model/provider labels, changed files,
// approval stats, the transcript-recovered plan reference, and the last recorded
// permission mode.
func sessionMetadata(s *session.Session) map[string]any {
	return session.Metadata{
		Model: s.Model, Provider: s.Provider, Files: s.Files,
		Todos: s.Todos, Approvals: s.Approvals, Plan: s.Plan, PermissionMode: s.PermissionMode,
		Name: s.Name,
	}.Encode()
}

// subagentsDir is where Claude Code stores a session's sub-agent transcripts.
func subagentsDir(rootTranscriptPath string) string {
	return filepath.Join(strings.TrimSuffix(rootTranscriptPath, ".jsonl"), "subagents")
}
