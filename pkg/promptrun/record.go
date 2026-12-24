package promptrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/runowner"
	"github.com/flanksource/captain/pkg/runtimeprofiles"
	"github.com/flanksource/captain/pkg/sessiontree"
	"github.com/google/uuid"
)

// Recording files a run in Captain's store. Captain owns every write to its
// tables: a host describes where the run belongs and writes only its own rows,
// through Link, inside the admission transaction.
//
// The run is admitted (pending, with its plain spec and resolution metadata)
// before anything is dispatched, started once setup has run, and finished with
// its outcome, iterations and notices. A store write that fails fails the run.
type Recording struct {
	// DB is the Captain store the run is filed in.
	DB *database.DB
	// Placement names the session the run is admitted on.
	Placement Placement
	// PromptRunID is the run's id when the host chose it; nil generates one.
	// With AdmissionKey it makes admission idempotent: a replay resolves the
	// run already admitted instead of creating a second one.
	PromptRunID  uuid.UUID
	AdmissionKey string
	Origin       string
	SpecProfile  string
	BatchID      *uuid.UUID
	// ParentRunID files the run as a child of another run in the same session
	// tree, e.g. a prompt a hook of that run started.
	ParentRunID *uuid.UUID
	// InputPlanID / InputPlanRevisionID name the plan the run executes.
	InputPlanID         *uuid.UUID
	InputPlanRevisionID *uuid.UUID
	// PromptMarkdown and VerificationMarkdown are the human-readable prompt and
	// definition of done the run was given, stored as written.
	PromptMarkdown       string
	VerificationMarkdown string
	// Runtime is what the host asked for: its run mode, driver and requested
	// selection. The resolved selection is filled in when the run starts.
	Runtime database.PromptRunRuntime
	// Metadata is the host's own facts about the run (e.g. the commit or event
	// it acts on), stored in captain_prompt_runs.metadata beside Captain's
	// resolution metadata. Values are stored as their JSON encoding. A key
	// Captain records itself (see RunMetadata) is refused.
	Metadata map[string]any
	// Link writes the host's own rows for the admitted run. It runs inside the
	// admission transaction; an error rolls back the sessions and the run, and
	// nothing is dispatched.
	Link func(ctx context.Context, tx *database.DB, run *database.PromptRun) error
	// Admitted tells the host its admitted run is about to be dispatched, once
	// the run passed preflight and before a provider is built or a sandbox
	// handed the run, wherever the run executes. An error fails the run, which
	// is recorded as failed, and nothing is dispatched.
	Admitted func() error
	// Outcome classifies the finished run; nil means DefaultOutcome. A host
	// whose prompt answers in an envelope of its own (an "ask" status in its
	// structured output) maps that here.
	Outcome func(result Result, runErr error, stopped bool) (Outcome, error)
}

// Placement is the session a run is admitted on: an existing one, or a session
// tree to ensure in the admission transaction, whose last entry is the
// admission session.
type Placement struct {
	SessionID uuid.UUID
	Sessions  []database.CreateSessionInput
}

// AdmittedSessionID is the id of the session the run is admitted on, known
// before admission: the existing session, or the admission session's id when
// the tree names one. uuid.Nil means the admission session's id is assigned
// only when it is ensured (a tree keyed by provider session id).
func (p Placement) AdmittedSessionID() uuid.UUID {
	if p.SessionID != uuid.Nil {
		return p.SessionID
	}
	if len(p.Sessions) == 0 {
		return uuid.Nil
	}
	return p.Sessions[len(p.Sessions)-1].ID
}

func (p Placement) validate() error {
	switch {
	case p.SessionID != uuid.Nil && len(p.Sessions) > 0:
		return errors.New("promptrun: recording placement names both an existing session and a session tree")
	case p.SessionID == uuid.Nil && len(p.Sessions) == 0:
		return errors.New("promptrun: recording placement names no session: set Placement.SessionID or Placement.Sessions")
	}
	return nil
}

func (p Placement) resolve(ctx context.Context, tx *database.DB) (*database.Session, error) {
	if p.SessionID != uuid.Nil {
		return tx.GetSession(ctx, p.SessionID)
	}
	sessions, err := sessiontree.EnsureTx(ctx, tx, p.Sessions)
	if err != nil {
		return nil, err
	}
	return sessions[len(sessions)-1], nil
}

// Admit files in.Record's admission and dispatches nothing: the placement
// sessions, the pending run with in.Resolved's plain spec and its resolution
// metadata (in.RuntimePresets, in.RuntimeProfile), then the host's Link — all
// in one transaction, which a Link error rolls back. A replayed AdmissionKey
// resolves the run already admitted; one that already finished is
// ErrRunFinished. This process claims the admitted run as its driver (see
// runowner), and a session held by a run whose driver is gone is reclaimed
// first. Run admits through it before dispatch.
func Admit(ctx context.Context, in Input) (*database.PromptRun, error) {
	rec := in.Record
	if rec == nil {
		return nil, errors.New("promptrun: admitting a run requires a recording")
	}
	if rec.DB == nil {
		return nil, errors.New("promptrun: recording has no database")
	}
	if err := rec.Placement.validate(); err != nil {
		return nil, err
	}
	rendered, err := SpecDocument(in.Resolved.Spec)
	if err != nil {
		return nil, err
	}
	metadata, err := RunMetadata(in.Resolved, in.RuntimePresets, in.RuntimeProfile)
	if err != nil {
		return nil, err
	}
	if err := mergeHostMetadata(metadata, rec.Metadata); err != nil {
		return nil, err
	}
	var out *database.PromptRun
	err = rec.DB.Transaction(ctx, func(tx *database.DB) error {
		session, err := rec.Placement.resolve(ctx, tx)
		if err != nil {
			return fmt.Errorf("promptrun: place run: %w", err)
		}
		run, err := createRun(ctx, tx, database.CreatePromptRunInput{
			ID: rec.PromptRunID, SessionID: session.ID, BatchID: rec.BatchID, ParentRunID: rec.ParentRunID,
			InputPlanID: rec.InputPlanID, InputPlanRevisionID: rec.InputPlanRevisionID,
			Origin: rec.Origin, SpecProfile: rec.SpecProfile, AdmissionKey: rec.AdmissionKey,
			RenderedSpec: rendered, Metadata: metadata, Runtime: rec.Runtime,
			PromptMarkdown: rec.PromptMarkdown, VerificationMarkdown: rec.VerificationMarkdown,
		})
		if err != nil {
			return fmt.Errorf("promptrun: admit run: %w", err)
		}
		if finishedRun(run.State) {
			return fmt.Errorf("%w: admission resolved run %s, which is %s", ErrRunFinished, run.ID, run.State)
		}
		// A run taken over is claimed from the caller that started it, whose heartbeat may not have
		// gone stale yet.
		if run, err = runowner.Claim(ctx, tx, run.ID, runowner.ClaimOptions{TakeOver: len(in.TakeOver) > 0}); err != nil {
			return fmt.Errorf("promptrun: claim run: %w", err)
		}
		if rec.Link != nil {
			if err := rec.Link(ctx, tx, run); err != nil {
				return fmt.Errorf("promptrun: link run %s: %w", run.ID, err)
			}
		}
		out = run
		return nil
	})
	return out, err
}

// createRun files the run, first reclaiming the run holding its session when
// nothing drives that one any more: a driver that exited before settling its
// run would otherwise lock the session for good. A held session is retried
// once whatever the reclaim found, so the conflict names whichever run holds
// it now — a contender's fresh run, when two admissions reclaimed together.
func createRun(ctx context.Context, tx *database.DB, input database.CreatePromptRunInput) (*database.PromptRun, error) {
	run, err := tx.CreatePromptRun(ctx, input)
	var held *database.ActiveRunConflictError
	if !errors.As(err, &held) {
		return run, err
	}
	if _, err := runowner.Reclaim(ctx, tx, held.Run.ID); err != nil {
		return nil, fmt.Errorf("reclaim run %s holding session %s: %w", held.Run.ID, held.SessionID, err)
	}
	return tx.CreatePromptRun(ctx, input)
}

// SpecDocument is the spec as the plain JSON object rendered_spec stores. Every
// writer of captain_prompt_runs.rendered_spec builds it here.
func SpecDocument(spec api.Spec) (map[string]any, error) {
	return jsonObject("rendered spec", spec)
}

// RunMetadata is how the spec came to be: the layer trace, per-field
// provenance, resolution warnings and the runtime catalog selections, as
// captain_prompt_runs.metadata stores it. Empty entries are omitted rather
// than stored as empty values; nil presets or profile record none.
func RunMetadata(resolved api.ResolvedSpec, presets *runtimeprofiles.PresetResolution, profile *runtimeprofiles.Resolution) (map[string]any, error) {
	values := map[string]any{}
	if len(resolved.Trace) > 0 {
		values["specTrace"] = resolved.Trace
	}
	if len(resolved.Provenance) > 0 {
		values["specProvenance"] = resolved.Provenance
	}
	if len(resolved.Warnings) > 0 {
		values["specWarnings"] = resolved.Warnings
	}
	if presets != nil && len(presets.Presets) > 0 {
		values["runtimePresets"] = presets.Presets
	}
	if profile != nil {
		values["runtimeProfile"] = struct {
			Profile runtimeprofiles.Profile  `json:"profile"`
			Presets []runtimeprofiles.Preset `json:"presets"`
		}{Profile: profile.Profile, Presets: profile.Presets}
	}
	return jsonObject("run metadata", values)
}

// runMetadataKeys are the metadata keys RunMetadata owns; a host may not set them.
var runMetadataKeys = []string{"specTrace", "specProvenance", "specWarnings", "runtimePresets", "runtimeProfile"}

func mergeHostMetadata(metadata, host map[string]any) error {
	if len(host) == 0 {
		return nil
	}
	for key := range host {
		if slices.Contains(runMetadataKeys, key) {
			return fmt.Errorf("promptrun: recording metadata key %q is recorded by Captain", key)
		}
	}
	encoded, err := jsonObject("recording metadata", host)
	if err != nil {
		return err
	}
	maps.Copy(metadata, encoded)
	return nil
}

// RecordHostMetadata merges a host's own facts about a run it learned after
// admitting it (where a remote sandbox ran it, say) into the run's metadata,
// as Recording.Metadata does at admission. Each key replaces the one stored
// under it, and a key the host leaves out is kept; a key Captain records
// itself is refused, writing nothing. A finished run still takes them.
func RecordHostMetadata(ctx context.Context, db *database.DB, runID uuid.UUID, metadata map[string]any) error {
	host := map[string]any{}
	if err := mergeHostMetadata(host, metadata); err != nil {
		return err
	}
	if len(host) == 0 {
		return nil
	}
	_, err := updateRun(ctx, db, runID, func(*database.PromptRun) (database.UpdatePromptRunInput, bool) {
		return database.UpdatePromptRunInput{Metadata: &host}, true
	})
	if err != nil {
		return fmt.Errorf("promptrun: record host metadata on run %s: %w", runID, err)
	}
	return nil
}

func jsonObject(what string, value any) (map[string]any, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("promptrun: encode %s: %w", what, err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("promptrun: decode %s as an object: %w", what, err)
	}
	return out, nil
}

func finishedRun(state database.PromptRunState) bool {
	switch state {
	case database.PromptRunStateSucceeded, database.PromptRunStateFailed, database.PromptRunStateCancelled:
		return true
	}
	return false
}
