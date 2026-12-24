package aichat

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/chat"
	"github.com/flanksource/captain/pkg/database"
)

type messageInput struct {
	chat.Message
	Delivery       string            `json:"delivery"`
	ExpectedTurnID string            `json:"expectedTurnId"`
	Files          []UIPart          `json:"files,omitempty"`
	Context        string            `json:"context,omitempty"`
	ContextItems   []ChatContextItem `json:"contextItems,omitempty"`
}

func (s *Service) chatTarget(w http.ResponseWriter, r *http.Request) (ThreadStore, *promptQueue, *activeTurn, string) {
	store := s.threadStore(w, r)
	if store == nil {
		return nil, nil, nil, ""
	}
	id := r.PathValue("id")
	var updated time.Time
	if ds, ok := store.(*DatabaseThreadStore); ok {
		overview, err := ds.getOverview(r.Context(), id)
		if err != nil {
			http.Error(w, err.Error(), requestErrorStatus(err))
			return nil, nil, nil, ""
		}
		if overview.Source != "aichat" || overview.ID.String() != id {
			http.Error(w, "invalid chat session", http.StatusConflict)
			return nil, nil, nil, ""
		}
		updated = overview.UpdatedAt
	} else {
		thread, err := store.Get(r.Context(), id)
		if err != nil {
			http.Error(w, err.Error(), requestErrorStatus(err))
			return nil, nil, nil, ""
		}
		updated = thread.UpdatedAt
	}
	s.activeMu.Lock()
	active := s.active[id]
	s.activeMu.Unlock()
	return store, s.prompts(store, id), active, updated.UTC().Format(time.RFC3339Nano)
}

func (turn *activeTurn) deliveryCapabilities() (string, chat.Capabilities) {
	runID := ""
	if turn != nil && turn.execution != nil {
		runID = turn.execution.PromptRunID()
	}
	return runID, chat.Capabilities{Steer: turn.steerable(), FollowUp: true, Interrupt: turn != nil, Resume: true}
}

func (s *Service) handleChatState(w http.ResponseWriter, r *http.Request) {
	_, q, active, revision := s.chatTarget(w, r)
	if q == nil {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	rows, err := q.pending(r.Context())
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	queued := make([]chat.Message, 0, len(rows))
	for _, row := range rows {
		if q.claimed(row) {
			continue
		}
		req, err := queuedRequest(row)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
		msg := req.Messages[0]
		var parts []string
		for _, part := range msg.Parts {
			if part.Type == "text" {
				parts = append(parts, part.Text)
			} else {
				parts = append(parts, part.Filename)
			}
		}
		queued = append(queued, chat.Message{MessageID: msg.ID, Text: strings.Join(parts, " "), ExpiresAt: row.ExpiresAt})
	}
	status, turnID := "idle", ""
	if active != nil {
		status, turnID = "running", active.id
	} else if q.draining {
		status = "starting"
	}
	runID, caps := active.deliveryCapabilities()
	state := map[string]any{"revision": revision, "status": status, "queued": queued, "turnId": turnID, "error": q.failure, "capabilities": caps}
	var unresolved []string
	if q.db != nil {
		unresolved, err = q.db.UnresolvedPrompts(r.Context(), q.session)
		if err != nil {
			http.Error(w, err.Error(), 500)
			return
		}
	} else {
		for _, row := range q.memory {
			if row.State == database.PromptUnresolved {
				unresolved = append(unresolved, strings.TrimPrefix(row.IdempotencyKey, "prompt:"))
			}
		}
	}
	if len(unresolved) > 0 {
		state["unresolved"] = unresolved
	}
	if err := writeJSON(w, 200, map[string]any{"runId": runID, "capabilities": caps, "state": state}); err != nil {
		serviceLog.Errorf("chat state: %v", err)
	}
}

func (s *Service) handleSessionMessage(w http.ResponseWriter, r *http.Request) {
	var input messageInput
	if err := json.NewDecoder(r.Body).Decode(&input); err != nil || strings.TrimSpace(input.MessageID) == "" || input.Expired(time.Now()) {
		http.Error(w, "messageId and a valid, unexpired message required", 400)
		return
	}
	store, q, turn, _ := s.chatTarget(w, r)
	if q == nil {
		return
	}
	ctx := context.WithoutCancel(r.Context())
	var err error
	status := "queued"
	switch input.Delivery {
	case "", chat.Steer:
		status, err = s.submitPrompt(ctx, store, q, turn, r.PathValue("id"), input)
	case chat.Queue:
		q.mu.Lock()
		err = q.submit(ctx, store, r.PathValue("id"), turn, input)
		q.mu.Unlock()
	case chat.Cancel:
		status = "cancelled"
		q.mu.Lock()
		err = q.cancel(ctx, input.MessageID)
		q.mu.Unlock()
	default:
		err = RequestError(400, "unknown message delivery")
	}
	if err != nil {
		code := requestErrorStatus(err)
		if errors.Is(err, database.ErrTurnRequestConflict) || errors.Is(err, database.ErrTurnRequestNotFound) {
			code = 409
		}
		http.Error(w, err.Error(), code)
		return
	}
	runID, caps := turn.deliveryCapabilities()
	if err := writeJSON(w, 202, map[string]any{"runId": runID, "capabilities": caps, "messageId": input.MessageID, "status": status}); err != nil {
		serviceLog.Errorf("chat message: %v", err)
	}
}

func (q *promptQueue) submit(ctx context.Context, store ThreadStore, id string, turn *activeTurn, input messageInput) error {
	msg := UIMessage{ID: input.MessageID, Role: "user"}
	if text := strings.TrimSpace(input.Text); text != "" {
		msg.Parts = append(msg.Parts, UIPart{Type: "text", Text: text})
	}
	for _, file := range input.Files {
		if file.Type != "file" || !validFileReference(file) {
			return RequestError(400, "expected an uploaded or inline file")
		}
		msg.Parts = append(msg.Parts, file)
	}
	if len(msg.Parts) == 0 {
		return RequestError(400, "message requires text or files")
	}
	if q.db != nil {
		if err := q.db.ExpirePrompts(ctx, q.session); err != nil {
			return err
		}
	}
	rows, err := q.pending(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if row.IdempotencyKey == "prompt:"+msg.ID {
			payload, err := promptPayload(ChatRequest{Messages: []UIMessage{msg}, Context: input.Context, ContextItems: input.ContextItems})
			if err != nil {
				return err
			}
			if row.State != database.TurnRequestStatePending || !database.SamePromptContent(row.Request, payload) {
				return database.ErrTurnRequestConflict
			}
			return nil
		}
	}
	if input.Delivery == chat.Queue && input.ExpectedTurnID != "" && (turn == nil || turn.id != input.ExpectedTurnID || !turn.accepting()) {
		return RequestError(http.StatusConflict, "The turn ended. Send your message again.")
	}
	req := ChatRequest{}
	if turn != nil {
		req = turn.request
	} else {
		thread, err := store.Get(ctx, id)
		if err != nil {
			return err
		}
		if thread.Runtime != nil {
			model := thread.Runtime.ToModel()
			// Model.Provider is not serialized. Preserve the locked family on reload.
			model.Name = thread.Runtime.Provider + "/" + thread.Runtime.Model
			req.Runtime = &model
		}
	}
	req.ID, req.ThreadID, req.Trigger, req.MessageID = id, id, "submit-message", ""
	req.ProviderSessionID = ""
	req.Context, req.ContextItems = input.Context, input.ContextItems
	req.Messages = []UIMessage{msg}
	return q.enqueue(ctx, req, chat.Deadline(time.Now(), input.ExpiresAt, chat.Queue))
}

func validFileReference(file UIPart) bool {
	if strings.TrimSpace(file.AttachmentID) != "" {
		return true
	}
	if _, id, ok := strings.Cut(file.URL, "/api/attachments/"); ok {
		return strings.TrimSpace(id) != ""
	}
	header, encoded, ok := strings.Cut(file.URL, ",")
	if !ok || !strings.HasPrefix(header, "data:") || !strings.HasSuffix(header, ";base64") || len(header) <= len("data:;base64") {
		return false
	}
	_, err := base64.StdEncoding.DecodeString(encoded)
	return err == nil && encoded != ""
}
