package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	sessionquery "github.com/flanksource/captain/pkg/session/query"
)

// sessionStreamKeepAlive is how often an idle follow stream sends an SSE
// comment so proxies and browsers keep the connection open.
var sessionStreamKeepAlive = 15 * time.Second

type sessionStreamAuthorizationKey struct{}

// WithSessionStreamAuthorization attaches a host authorization check that runs for each SSE write.
func WithSessionStreamAuthorization(ctx context.Context, authorize func(context.Context) error) context.Context {
	return context.WithValue(ctx, sessionStreamAuthorizationKey{}, authorize)
}

type sessionResumeResponse struct {
	View            string               `json:"view"`
	ID              string               `json:"id"`
	PermissionMode  api.PermissionMode   `json:"permissionMode,omitempty"`
	PermissionModes []api.PermissionMode `json:"permissionModes,omitempty"`
}

type sessionReadResponse struct {
	*session.Session
	DetailAvailable bool              `json:"detailAvailable"`
	DetailSource    map[string]string `json:"detailSource"`
	// PermissionModes are the postures a continued session may start with;
	// absent when the session cannot be resumed.
	PermissionModes []api.PermissionMode `json:"permissionModes,omitempty"`
}

// SessionHandler serves one Captain session by identity, with paths relative to
// wherever a host mounts it (captain serve and gavel mount it at
// /api/v1/sessions via http.StripPrefix):
//
//   - GET /{id} returns the unified session.Session that `captain sessions get`
//     composes, with the most recent 100 messages by default.
//     before=<message id> pages history: the messages ahead of that one (the
//     last `limit` of them), without events.
//   - GET /{id}?follow=1, or with Accept: text/event-stream, follows the session
//     over SSE: `entry` frames carry a session.Message upsert, `state` frames a
//     FollowState, `error` frames a terminal error, and `: ping` comments keep
//     an idle stream open. Every message is replayed first unless
//     after=<message id> names the newest one the reader already holds.
//     An unknown before or after cursor is a JSON 400.
//   - POST /{id}/tokens sizes the session's transcript rows in tokens.
//   - POST /{id}/message sends a ChatMessageRequest to the attached chat or
//     live Claude or Codex process, or resumes a saved session as a new agent-mode chat.
//     It answers 202 with a ChatMessageResponse.
//   - POST /{id}/deliver sends a SessionDeliverRequest into the session's live
//     process through its own channel (claude messaging socket, codex queue, or
//     cmux pane) and answers 202 with a deliver.Result. It never resumes: a
//     session with no live process is a 409, one with no channel a 422.
//   - GET /{id}/messages lists the session's captain inbox, oldest first, each
//     message with its state (queued, delivered or read) and the channel that
//     carried it: a SessionMessagesResponse.
//   - GET /{id}/requests lists the approvals and questions a session captain
//     runs is waiting on, from its control socket: a SessionRequestsResponse.
//   - POST /{id}/requests/{request}/answer answers one with an
//     api.ApprovalDecision body: 404 when it is no longer pending, 422 when
//     the decision does not fit it, 409 when the session has no live socket.
//   - PUT /{id}/metadata/{owner} stores a JSON body under owner (e.g. "gavel")
//     in the session's state file, beside the live-process facts, and answers 204.
//   - GET /{id}/chat answers the SessionChat projection of the session's live
//     chat run in this process.
//   - POST /{id}/interrupt pauses the live chat's active turn (a
//     ChatInterruptResponse); POST /{id}/permission-mode switches its posture
//     from a ChatPermissionModeRequest (a ChatPermissionModeResponse), and
//     POST /{id}/model its model from a ChatModelRequest (a ChatModelResponse).
//     All answer 202, and 409 when the session has no live chat in this process.
//     A switch the run's tool permissions deny is a 403.
//
// The chat, interrupt, permission-mode and model routes resolve {id} as a captain or
// provider session id, like the message route, and answer errors as JSON {error}.
func SessionHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{id}", sessionRead(captainDB))
	mux.HandleFunc("PATCH /{id}", handleRenameSession)
	mux.HandleFunc("POST /{id}/tokens", handleSessionTokens)
	mux.Handle("POST /{id}/message", handleSessionMessage(promptChats))
	mux.HandleFunc("POST /{id}/deliver", handleSessionDeliver)
	mux.HandleFunc("GET /{id}/messages", handleSessionMessages)
	mux.HandleFunc("GET /{id}/requests", handleSessionRequests)
	mux.HandleFunc("POST /{id}/requests/{request}/answer", handleSessionAnswer)
	mux.HandleFunc("PUT /{id}/metadata/{owner}", handleSessionMetadataPut)
	mux.Handle("GET /{id}/chat", handleSessionChat(promptChats))
	mux.Handle("POST /{id}/interrupt", handleSessionChatControl(promptChats, interruptChat))
	mux.Handle("POST /{id}/permission-mode", handleSessionChatControl(promptChats, switchChatPermissionMode))
	mux.Handle("POST /{id}/model", handleSessionChatControl(promptChats, switchChatModel))
	return mux
}

// SessionReader serves SessionHandler's GET /{id}, the read and follow of a session, from db,
// for a host that keeps Captain's tables in its own database. It serves none of the other routes.
func SessionReader(db *database.DB) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{id}", sessionRead(func(context.Context) (*database.DB, error) { return db, nil }))
	return mux
}

// sessionDB opens the database a session is read from.
type sessionDB func(context.Context) (*database.DB, error)

// sessionRead reads, or follows, the session {id} names in the database open opens.
func sessionRead(open sessionDB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if wantsSessionStream(r) {
			if r.URL.Query().Has("view") {
				writeSessionError(w, http.StatusBadRequest, "view cannot be combined with streaming", nil)
				return
			}
			streamSession(w, r, id, open)
			return
		}
		writeSessionRead(w, r, id, open)
	}
}

func writeSessionRead(w http.ResponseWriter, r *http.Request, id string, open sessionDB) {
	opts, err := sessionWindowFromQuery(id, r)
	if err != nil {
		writeSessionError(w, http.StatusBadRequest, err.Error(), nil)
		return
	}
	opts.Primary = r.URL.Query().Get("view") != "thread"
	db, err := trackedSessionDB(r.Context(), open)
	if err != nil {
		writeSessionError(w, sessionErrorStatus(err), err.Error(), nil)
		return
	}
	var checkpoint string
	if r.URL.Query().Get("checkpoint") == "1" || r.Header.Get("X-Change-Checkpoint") == "1" {
		var finish func()
		checkpoint, finish, err = sessionquery.TranscriptCheckpoint(r.Context(), db, id)
		if err != nil {
			writeSessionError(w, sessionErrorStatus(err), err.Error(), nil)
			return
		}
		defer finish()
	}
	result, err := runSessionGet(r.Context(), db, opts)
	if err != nil {
		writeSessionError(w, sessionErrorStatus(err), err.Error(), nil)
		return
	}
	if !opts.Primary {
		writeChatJSON(w, http.StatusOK, result)
		return
	}
	item := result.Sessions[0]
	if item.Detail == nil {
		writeSessionError(w, http.StatusInternalServerError,
			fmt.Sprintf("session %s has no composed aggregate", item.CaptainID), nil)
		return
	}
	if opts.resumeOnly {
		writeChatJSON(w, http.StatusOK, sessionResumeResponse{
			View: "resume", ID: item.CaptainID, PermissionMode: item.Detail.PermissionMode, PermissionModes: item.PermissionModes,
		})
		return
	}
	if checkpoint != "" {
		w.Header().Set("X-Change-Cursor", checkpoint)
	}
	writeChatJSON(w, http.StatusOK, sessionReadResponse{
		Session: item.Detail, DetailAvailable: item.DetailAvailable, DetailSource: item.DetailSource,
		PermissionModes: item.PermissionModes,
	})
}

func wantsSessionStream(r *http.Request) bool {
	if follow := r.URL.Query().Get("follow"); follow != "" {
		enabled, err := strconv.ParseBool(follow)
		return err == nil && enabled
	}
	return strings.Contains(r.Header.Get("Accept"), "text/event-stream")
}

func sessionWindowFromQuery(id string, r *http.Request) (SessionGetOptions, error) {
	opts := SessionGetOptions{ID: id, readPage: true}
	query := r.URL.Query()
	if query.Has("view") && (len(query["view"]) != 1 || query.Get("view") != "thread") {
		if len(query["view"]) != 1 || query.Get("view") != "resume" {
			return SessionGetOptions{}, fmt.Errorf("invalid session view %q: expected resume or thread", query["view"])
		}
		for _, name := range []string{"tail", "offset", "limit", "before", "after", "cursor", "checkpoint", "follow"} {
			if query.Has(name) {
				return SessionGetOptions{}, fmt.Errorf("view=resume cannot be combined with %s", name)
			}
		}
		if r.Header.Get("X-Change-Checkpoint") == "1" || r.Header.Get("Last-Event-ID") != "" {
			return SessionGetOptions{}, fmt.Errorf("view=resume cannot be combined with a transcript cursor")
		}
		opts.resumeOnly = true
		return opts, nil
	}
	for name, target := range map[string]*int{"tail": &opts.Tail, "offset": &opts.Offset, "limit": &opts.Limit} {
		raw := strings.TrimSpace(query.Get(name))
		if raw == "" {
			continue
		}
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 {
			return SessionGetOptions{}, fmt.Errorf("invalid %s %q: want a non-negative integer", name, raw)
		}
		if name != "offset" && (value == 0 || value > sessionquery.MaxTranscriptPageSize) {
			return SessionGetOptions{}, fmt.Errorf("invalid %s %q: want a value between 1 and %d", name, raw, sessionquery.MaxTranscriptPageSize)
		}
		*target = value
	}
	opts.Before = strings.TrimSpace(query.Get("before"))
	if opts.Before != "" && (opts.Tail > 0 || opts.Offset > 0) {
		return SessionGetOptions{}, fmt.Errorf("before cannot be combined with tail or offset")
	}
	if strings.TrimSpace(query.Get("limit")) == "" && query.Get("tail") == "" {
		if opts.Before != "" || query.Has("offset") {
			opts.Limit = sessionquery.DefaultTranscriptPageSize
		} else {
			opts.Tail = sessionquery.DefaultTranscriptPageSize
		}
	}
	return opts, nil
}

func sessionErrorStatus(err error) int {
	switch {
	case errors.Is(err, database.ErrSessionNotFound):
		return http.StatusNotFound
	case errors.Is(err, database.ErrSessionConflict):
		return http.StatusConflict
	case errors.Is(err, sessionquery.ErrTranscriptCursorExpired):
		return http.StatusConflict
	case errors.Is(err, database.ErrInvalidSession):
		return http.StatusBadRequest
	default:
		return http.StatusInternalServerError
	}
}

func writeSessionError(w http.ResponseWriter, status int, message string, fields map[string]any) {
	body := map[string]any{"error": message}
	for key, value := range fields {
		body[key] = value
	}
	writeChatJSON(w, status, body)
}

// streamSession follows a session over SSE until it ends or the client leaves.
// Errors before the stream opens are JSON responses, except to a client that
// accepts only an event stream: an EventSource never exposes a non-SSE body,
// so it gets the failure as one `error` frame instead of an unexplained
// connection error. Afterwards errors are always `error` frames.
func streamSession(w http.ResponseWriter, r *http.Request, id string, open sessionDB) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeSessionError(w, http.StatusInternalServerError, "the response writer cannot stream", nil)
		return
	}
	events, err := followSession(r, id, open)
	if err != nil && !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
		fields := map[string]any{}
		if errors.Is(err, sessionquery.ErrTranscriptCursorExpired) {
			fields["code"] = "session_stream_reset"
		}
		writeSessionError(w, sessionErrorStatus(err), err.Error(), fields)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()
	if err != nil {
		if writeErr := writeSessionFrame(w, sessionquery.FollowEvent{Err: err}); writeErr != nil {
			log.Warnf("captain session stream %s: report %v: %v", id, err, writeErr)
		}
		flusher.Flush()
		return
	}
	writeSessionFrames(w, flusher, r, events)
}

func followSession(r *http.Request, id string, open sessionDB) (<-chan sessionquery.FollowEvent, error) {
	db, err := open(r.Context())
	if err != nil {
		return nil, err
	}
	return sessionquery.Follow(r.Context(), db, id, sessionquery.FollowOptions{
		Replay: true, Tail: sessionquery.DefaultTranscriptPageSize, After: r.URL.Query().Get("after"),
		Cursor: firstNonEmpty(r.Header.Get("Last-Event-ID"), r.URL.Query().Get("cursor")),
	})
}

func writeSessionFrames(w http.ResponseWriter, flusher http.Flusher, r *http.Request, events <-chan sessionquery.FollowEvent) {
	keepAlive := time.NewTicker(sessionStreamKeepAlive)
	defer keepAlive.Stop()
	authorize, _ := r.Context().Value(sessionStreamAuthorizationKey{}).(func(context.Context) error)
	for {
		var err error
		select {
		case <-r.Context().Done():
			return
		case <-keepAlive.C:
			if !authorizeSessionFrame(r.Context(), authorize, w, flusher) {
				return
			}
			_, err = fmt.Fprint(w, ": ping\n\n")
		case event, open := <-events:
			if !open {
				return
			}
			if !authorizeSessionFrame(r.Context(), authorize, w, flusher) {
				return
			}
			err = writeSessionFrame(w, event)
		}
		if err != nil {
			log.Warnf("captain session stream %s stopped: %v", r.PathValue("id"), err)
			return
		}
		flusher.Flush()
	}
}

func authorizeSessionFrame(ctx context.Context, authorize func(context.Context) error, w http.ResponseWriter, flusher http.Flusher) bool {
	if authorize == nil {
		return true
	}
	if err := authorize(ctx); err != nil {
		if writeErr := writeSessionFrame(w, sessionquery.FollowEvent{Err: sessionAccessRevoked{cause: err}}); writeErr != nil {
			log.Warnf("captain session stream authorization: report %v: %v", err, writeErr)
		}
		flusher.Flush()
		return false
	}
	return true
}

type sessionAccessRevoked struct{ cause error }

func (e sessionAccessRevoked) Error() string { return e.cause.Error() }

func writeSessionFrame(w http.ResponseWriter, event sessionquery.FollowEvent) error {
	name, payload := "", any(nil)
	switch {
	case event.Err != nil:
		body := map[string]string{"error": event.Err.Error()}
		var revoked sessionAccessRevoked
		switch {
		case errors.Is(event.Err, sessionquery.ErrTranscriptCursorExpired):
			body["code"] = "session_stream_reset"
		case errors.As(event.Err, &revoked):
			body["code"] = "session_access_revoked"
		}
		name, payload = "error", body
	case event.Message != nil:
		name, payload = "entry", event.Message
	case event.State != nil:
		name, payload = "state", event.State
	default:
		return errors.New("follow produced an empty event")
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode %s frame: %w", name, err)
	}
	if event.Cursor != "" {
		_, err = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", event.Cursor, name, data)
	} else {
		_, err = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", name, data)
	}
	return err
}

func handleRenameSession(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if activeDatabaseContextName(ctx) != defaultDatabaseContextName {
		writeSessionError(w, http.StatusForbidden, "database context is read-only", nil)
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeSessionError(w, 400, "invalid Captain session ID", nil)
		return
	}
	var body struct {
		Title string `json:"title"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeSessionError(w, 400, err.Error(), nil)
		return
	}
	db, err := captainDB(ctx)
	if err != nil {
		writeSessionError(w, 500, err.Error(), nil)
		return
	}
	row, err := db.SetSessionTitle(ctx, database.SetSessionTitleInput{ID: id, Title: body.Title, Source: database.SessionTitleUser})
	if err != nil {
		writeSessionError(w, sessionErrorStatus(err), err.Error(), nil)
		return
	}
	if cache := SessionCacheFromContext(ctx); cache != nil {
		if err := cache.Refresh(ctx, id); err != nil {
			writeSessionError(w, 500, err.Error(), nil)
			return
		}
		if err := cache.Touch(ctx, id); err != nil {
			writeSessionError(w, 500, err.Error(), nil)
			return
		}
	}
	writeChatJSON(w, 200, map[string]string{"id": id.String(), "title": row.Title})
}
