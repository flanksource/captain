package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/deliver"
	sessionprocess "github.com/flanksource/captain/pkg/session/process"
	sessionstate "github.com/flanksource/captain/pkg/session/state"
	clickyprocess "github.com/flanksource/clicky/process"
)

type SessionDeliverOptions struct {
	ID   string `args:"true" help:"Captain session ID or provider session ID of a live session"`
	Text string `flag:"text" help:"Message to deliver into the session"`
}

// SessionDeliverRequest is the body of POST /api/v1/sessions/{id}/deliver.
type SessionDeliverRequest struct {
	Text string `json:"text"`
}

var (
	readProcessEnvironment = clickyprocess.Environment
	discoverProcesses      = clickyprocess.Discover
	sessionDeliverer       = deliver.Deliverer{}
	errSessionNotLive      = errors.New("no live process")
)

// RunSessionDeliver sends text into a live claude or codex session: over the
// control socket of one captain runs, else through its captain inbox,
// messaging socket, codex queue or cmux agent inbox, or into a synced Amp
// thread through Amp's API. A session that is not live is a 409.
func RunSessionDeliver(ctx context.Context, opts SessionDeliverOptions) (deliver.Result, error) {
	if strings.TrimSpace(opts.Text) == "" {
		return deliver.Result{}, newChatError(http.StatusBadRequest, "message text is required")
	}
	item, err := resolveSessionItem(ctx, opts.ID)
	if err != nil {
		return deliver.Result{}, err
	}
	result, err := deliverLiveSession(ctx, item, liveMessage{Text: opts.Text})
	if errors.Is(err, errSessionNotLive) {
		err = newChatError(http.StatusConflict, err.Error())
	}
	return result, err
}

// liveMessage is a message for a live session's own process.
type liveMessage struct {
	Text string
	// Model and PermissionMode, when set, must be what the live process already
	// runs: no live channel can switch either.
	Model          string
	PermissionMode api.PermissionMode
}

// deliverLiveSession answers 422 when the live session has no reachable
// channel and 502 when a channel failed after it may have taken the message.
func deliverLiveSession(ctx context.Context, item SessionGetItem, message liveMessage) (deliver.Result, error) {
	target, err := liveDeliveryTarget(ctx, item)
	if err != nil {
		return deliver.Result{}, err
	}
	if err := liveMessageMatches(item, message); err != nil {
		return deliver.Result{}, err
	}
	result, err := sessionDeliverer.Deliver(ctx, target, message.Text)
	switch {
	case errors.Is(err, deliver.ErrNoChannel):
		return result, newChatError(http.StatusUnprocessableEntity, err.Error())
	case err != nil:
		return result, newChatError(http.StatusBadGateway, err.Error())
	}
	return result, nil
}

// liveMessageMatches refuses, before anything is sent, a requested model or
// posture the live process cannot be confirmed to run: the socket, queue,
// inbox and cmux channels all deliver text into the process as it is.
func liveMessageMatches(item SessionGetItem, message liveMessage) error {
	if model := strings.TrimSpace(message.Model); model != "" {
		if err := liveSettingMatches(item, "model", strings.TrimSpace(resumeTargetOf(item).Model), model); err != nil {
			return err
		}
	}
	if message.PermissionMode == "" {
		return nil
	}
	var recorded api.PermissionMode
	if item.Detail != nil {
		recorded = item.Detail.PermissionMode
	}
	return liveSettingMatches(item, "permission mode", string(recorded), string(message.PermissionMode))
}

func liveSettingMatches(item SessionGetItem, setting, recorded, requested string) error {
	if recorded == requested {
		return nil
	}
	current := "an unrecorded " + setting
	if recorded != "" {
		current = fmt.Sprintf("%s %q", setting, recorded)
	}
	return newChatError(http.StatusConflict, fmt.Sprintf(
		"session %s is live under %s and a message cannot switch it to %q; send without a %s to continue under its current one",
		item.CaptainID, current, requested, setting))
}

// liveDeliveryTarget finds the session's live process. A session running
// captain-hook is found from its state file, whose process the hook recorded
// and whose start time guards against PID reuse. Otherwise the process is
// discovered and its environment re-read now, so the target reflects the
// process as it is rather than the last sample, and a PID since reused by
// another session is refused.
func liveDeliveryTarget(ctx context.Context, item SessionGetItem) (deliver.Target, error) {
	source := resumeTargetOf(item).Source
	// An Amp thread runs in its orb, not here: Amp's API is its channel.
	if source == api.TranscriptSourceAmp {
		return deliver.Target{Source: source, SessionID: item.ProviderSessionID}, nil
	}
	if target, ok, err := hookedDeliveryTarget(item, source); err != nil || ok {
		return target, err
	}
	if (source == "claude" || source == "codex") && item.ProviderSessionID != "" {
		processes, err := discoverSessionProcesses()
		if err != nil {
			return deliver.Target{}, err
		}
		if process := originalSessionProcess(processes, source, item.ProviderSessionID); process != nil {
			enrichSurfacesFromCmux([]agentProcess{*process})
			return processDeliveryTarget(ctx, item, *process)
		}
	}
	live, err := RunSessionList(ctx, SessionListOptions{Live: true, Source: source, All: true, Full: true})
	if err != nil {
		return deliver.Target{}, err
	}
	var record *SessionRecord
	for i := range live.Sessions {
		candidate := &live.Sessions[i]
		if source == "codex" && candidate.Live != nil && candidate.Live.PID == 0 &&
			candidate.Key == item.CaptainID && candidate.ID == item.ProviderSessionID &&
			candidate.Live.Environment[deliver.EnvCodexHome] != "" {
			return deliver.Target{Source: source, SessionID: candidate.ID, Environment: candidate.Live.Environment}, nil
		}
		if candidate.Live != nil && candidate.Live.PID > 0 &&
			(candidate.Key == item.CaptainID || (item.ProviderSessionID != "" && candidate.Live.SessionID == item.ProviderSessionID)) {
			record = candidate
			break
		}
	}
	if record == nil {
		return deliver.Target{}, fmt.Errorf("session %s has %w", item.CaptainID, errSessionNotLive)
	}
	process := agentProcess{PID: record.Live.PID, Source: record.Source, Surface: record.Live.Surface}
	return processDeliveryTarget(ctx, item, process)
}

// The process that originally opened the session takes precedence over a later
// resume of the same transcript and over sampled or cwd-inferred identity.
func originalSessionProcess(processes []agentProcess, source, sessionID string) *agentProcess {
	var original *agentProcess
	for i := range processes {
		process := &processes[i]
		if process.Source != source || process.PID <= 0 || process.Status == "zombie" || process.Status == "exited" || declaredSessionID(process) != sessionID {
			continue
		}
		if original == nil || (process.StartedAt != nil && (original.StartedAt == nil || process.StartedAt.Before(*original.StartedAt))) {
			original = process
		}
	}
	return original
}

// hookedDeliveryTarget is the target a live state file names: one whose
// captain-hook process or captain control socket is still served.
func hookedDeliveryTarget(item SessionGetItem, source string) (deliver.Target, bool, error) {
	if item.ProviderSessionID == "" || (source != "claude" && source != "codex") {
		return deliver.Target{}, false, nil
	}
	store, err := sessionDeliverer.StateStore()
	if err != nil {
		return deliver.Target{}, false, err
	}
	session, err := store.Load(item.ProviderSessionID)
	if errors.Is(err, os.ErrNotExist) {
		return deliver.Target{}, false, nil
	}
	if err != nil {
		return deliver.Target{}, false, err
	}
	hooked := session.Process != nil && session.EndedAt == nil && sessionstate.Live(*session.Process)
	if !hooked && !session.Control.Live() {
		return deliver.Target{}, false, nil
	}
	return deliver.Target{Source: source, SessionID: item.ProviderSessionID, Surface: session.Surface}, true, nil
}

func processDeliveryTarget(ctx context.Context, item SessionGetItem, process agentProcess) (deliver.Target, error) {
	env, err := readProcessEnvironment(ctx, process.PID, clickyprocess.EnvironmentOptions{Keys: deliver.MessagingKeys})
	if err != nil {
		// An unreadable environment falls back to the pane recorded at discovery
		// only while that same process still runs: once it exits, the pane may
		// host another session.
		verifiedPane := process.Surface != nil && process.Surface.SurfaceID != "" &&
			item.ProviderSessionID != "" && declaredSessionID(&process) == item.ProviderSessionID
		if verifiedPane && ctx.Err() == nil {
			snapshot, discoverErr := discoverProcesses(ctx, clickyprocess.SnapshotOptions{})
			if discoverErr != nil {
				return deliver.Target{}, fmt.Errorf("checking session %s's process %d is still running: %w", item.CaptainID, process.PID, discoverErr)
			}
			verifiedPane = stillRunning(snapshot, process.PID, process.StartedAt)
		}
		if !verifiedPane || ctx.Err() != nil {
			return deliver.Target{}, newChatError(http.StatusConflict,
				fmt.Sprintf("session %s's process %d is no longer readable: %v", item.CaptainID, process.PID, err))
		}
	} else if err := requireStillRunning(ctx, item, process); err != nil {
		// Checked after the read, so the environment cannot belong to a later
		// process that reused the PID.
		return deliver.Target{}, err
	}
	_, declared := sessionprocess.IdentityFromEnvironment(env)
	if process.Source == "codex" {
		declared = env["CODEX_THREAD_ID"]
	}
	if declared != "" && declared != item.ProviderSessionID {
		return deliver.Target{}, newChatError(http.StatusConflict,
			fmt.Sprintf("process %d now runs session %s, not %s", process.PID, declared, item.ProviderSessionID))
	}
	return deliver.Target{
		Source: process.Source, SessionID: item.ProviderSessionID,
		Environment: env, Surface: process.Surface,
	}, nil
}

func requireStillRunning(ctx context.Context, item SessionGetItem, process agentProcess) error {
	snapshot, err := discoverProcesses(ctx, clickyprocess.SnapshotOptions{})
	if err != nil {
		return fmt.Errorf("checking session %s's process %d is still running: %w", item.CaptainID, process.PID, err)
	}
	if !stillRunning(snapshot, process.PID, process.StartedAt) {
		return newChatError(http.StatusConflict,
			fmt.Sprintf("session %s's process %d is no longer running", item.CaptainID, process.PID))
	}
	return nil
}

// stillRunning reports whether snapshot still holds the process discovered as
// pid: present, not exited, and not a later process that reused its PID.
func stillRunning(snapshot *clickyprocess.Snapshot, pid int, startedAt *time.Time) bool {
	current, found := snapshot.Get(pid)
	if !found || current.Status == "zombie" || current.Status == "exiting" || current.Status == "exited" {
		return false
	}
	return startedAt == nil || current.StartedAt == nil || current.StartedAt.Equal(*startedAt)
}

// SessionMessagesResponse is GET /api/v1/sessions/{id}/messages.
type SessionMessagesResponse struct {
	Messages []sessionstate.Message `json:"messages"`
}

// RunSessionMessages lists a session's captain inbox. A session that never ran
// captain-hook has an empty inbox.
func RunSessionMessages(ctx context.Context, id string) (SessionMessagesResponse, error) {
	item, err := resolveSessionItem(ctx, id)
	if err != nil {
		return SessionMessagesResponse{}, err
	}
	if item.ProviderSessionID == "" {
		return SessionMessagesResponse{}, newChatError(http.StatusUnprocessableEntity,
			fmt.Sprintf("session %s has no provider session id", item.CaptainID))
	}
	store, err := sessionDeliverer.StateStore()
	if err != nil {
		return SessionMessagesResponse{}, err
	}
	messages, err := store.Messages(item.ProviderSessionID)
	if err != nil {
		return SessionMessagesResponse{}, err
	}
	if messages == nil {
		messages = []sessionstate.Message{}
	}
	return SessionMessagesResponse{Messages: messages}, nil
}

func handleSessionMessages(w http.ResponseWriter, r *http.Request) {
	response, err := RunSessionMessages(r.Context(), r.PathValue("id"))
	if err != nil {
		writeChatError(w, err)
		return
	}
	writeChatJSON(w, http.StatusOK, response)
}

// sessionMetadataOwner is a namespace a host writes its session links under,
// e.g. "gavel".
var sessionMetadataOwner = regexp.MustCompile(`^[a-z][a-z0-9-]{0,63}$`)

// RunSessionMetadataPut stores raw under owner in the session's state file,
// replacing what that owner wrote before and leaving other owners' entries.
func RunSessionMetadataPut(ctx context.Context, id, owner string, raw json.RawMessage) error {
	if !sessionMetadataOwner.MatchString(owner) {
		return newChatError(http.StatusBadRequest, fmt.Sprintf("invalid metadata owner %q: want lowercase letters, digits and dashes", owner))
	}
	if !json.Valid(raw) {
		return newChatError(http.StatusBadRequest, "metadata body must be JSON")
	}
	item, err := resolveSessionItem(ctx, id)
	if err != nil {
		return err
	}
	if item.ProviderSessionID == "" {
		return newChatError(http.StatusUnprocessableEntity, fmt.Sprintf("session %s has no provider session id", item.CaptainID))
	}
	store, err := sessionDeliverer.StateStore()
	if err != nil {
		return err
	}
	_, err = store.Update(item.ProviderSessionID, func(s *sessionstate.State) error {
		if s.Metadata == nil {
			s.Metadata = map[string]json.RawMessage{}
		}
		s.Metadata[owner] = raw
		return nil
	})
	return err
}

func handleSessionMetadataPut(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeChatError(w, newChatError(http.StatusBadRequest, err.Error()))
		return
	}
	if err := RunSessionMetadataPut(r.Context(), r.PathValue("id"), r.PathValue("owner"), raw); err != nil {
		writeChatError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func handleSessionDeliver(w http.ResponseWriter, r *http.Request) {
	var request SessionDeliverRequest
	if !decodeChatRequest(w, r, &request) {
		return
	}
	result, err := RunSessionDeliver(r.Context(), SessionDeliverOptions{ID: r.PathValue("id"), Text: request.Text})
	if err != nil {
		writeChatError(w, err)
		return
	}
	writeChatJSON(w, http.StatusAccepted, result)
}
