package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session"
	"github.com/google/uuid"
)

func handlePromptRunMessage(chats *chatBroker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		chat, ok := chats.getRun(r.PathValue("runId"))
		if !ok {
			http.Error(w, "unknown run", http.StatusNotFound)
			return
		}
		var request ChatMessageRequest
		if !decodeChatRequest(w, r, &request) {
			return
		}
		response, err := chat.send(r.Context(), request)
		if err != nil {
			writeChatError(w, err)
			return
		}
		writeChatJSON(w, http.StatusAccepted, response)
	}
}

// chatControl is an operation on a live chat run, served both run-scoped
// (/api/captain/prompt/runs/{runId}/...) and session-scoped (SessionHandler).
type chatControl func(r *http.Request, chat *chatSession) (any, error)

// interruptChat pauses the chat's active turn: a ChatInterruptResponse.
func interruptChat(r *http.Request, chat *chatSession) (any, error) {
	return chat.interrupt(r.Context())
}

// finishChat ends an idle chat as successful.
func finishChat(_ *http.Request, chat *chatSession) (any, error) {
	if err := chat.finish(); err != nil {
		return nil, err
	}
	return map[string]string{"status": "finishing"}, nil
}

// switchChatPermissionMode reads a ChatPermissionModeRequest and switches the
// chat's posture: a ChatPermissionModeResponse.
func switchChatPermissionMode(r *http.Request, chat *chatSession) (any, error) {
	var request ChatPermissionModeRequest
	if err := readChatRequest(r, &request); err != nil {
		return nil, err
	}
	return chat.setPermissionMode(r.Context(), request.Mode)
}

// switchChatModel reads a ChatModelRequest and switches the chat's model: a
// ChatModelResponse.
func switchChatModel(r *http.Request, chat *chatSession) (any, error) {
	var request ChatModelRequest
	if err := readChatRequest(r, &request); err != nil {
		return nil, err
	}
	return chat.setModel(r.Context(), request.Model)
}

func handlePromptRunControl(chats *chatBroker, control chatControl) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		chat, ok := chats.getRun(r.PathValue("runId"))
		if !ok {
			http.Error(w, "unknown run", http.StatusNotFound)
			return
		}
		response, err := control(r, chat)
		if err != nil {
			writeChatError(w, err)
			return
		}
		writeChatJSON(w, http.StatusAccepted, response)
	}
}

func handlePromptRunStop() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch err := StopPromptRun(r.PathValue("runId")); {
		case errors.Is(err, ErrUnknownPromptRun):
			http.Error(w, "unknown run", http.StatusNotFound)
		case errors.Is(err, ErrPromptRunTerminal):
			writeChatError(w, newChatError(http.StatusConflict, "run is terminal"))
		case err != nil:
			writeChatError(w, newChatError(http.StatusInternalServerError, err.Error()))
		default:
			writeChatJSON(w, http.StatusAccepted, map[string]string{"status": "stopping"})
		}
	}
}

func handleSessionMessage(chats *chatBroker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request ChatMessageRequest
		if !decodeChatRequest(w, r, &request) {
			return
		}
		if err := validateWorktreeRecovery(request.Worktree); err != nil {
			writeChatError(w, err)
			return
		}
		item, err := resolveSessionItem(r.Context(), r.PathValue("id"))
		if err != nil {
			writeChatError(w, err)
			return
		}
		if chat, ok := chats.getSession(item.ProviderSessionID); ok {
			response, sendErr := chat.send(r.Context(), request)
			if sendErr != nil {
				writeChatError(w, sendErr)
				return
			}
			writeChatJSON(w, http.StatusAccepted, response)
			return
		}
		if request.Delivery != "" {
			writeChatError(w, newChatError(http.StatusConflict, "explicit delivery requires an attached chat"))
			return
		}
		response, delivered, deliverErr := deliverLiveSessionMessage(r.Context(), item, request)
		if deliverErr != nil {
			writeChatError(w, deliverErr)
			return
		}
		if delivered {
			writeChatJSON(w, http.StatusAccepted, response)
			return
		}
		response, resumeErr := resumeSessionMessage(r.Context(), item, request)
		if resumeErr != nil {
			writeChatError(w, resumeErr)
			return
		}
		writeChatJSON(w, http.StatusAccepted, response)
	}
}

// deliverLiveSessionMessage permits a resume only when the session has no live
// process: a live process with no reachable channel is refused, since a second
// process would write to the same transcript.
func deliverLiveSessionMessage(ctx context.Context, item SessionGetItem, request ChatMessageRequest) (ChatMessageResponse, bool, error) {
	text := strings.TrimSpace(request.Text)
	if text == "" {
		return ChatMessageResponse{}, false, newChatError(http.StatusBadRequest, "message text is required")
	}
	result, err := deliverLiveSession(ctx, item, liveMessage{Text: text, Model: request.Model, PermissionMode: request.PermissionMode})
	if errors.Is(err, errSessionNotLive) {
		return ChatMessageResponse{}, false, nil
	}
	if err != nil {
		return ChatMessageResponse{}, false, err
	}
	messageID := strings.TrimSpace(request.MessageID)
	if messageID == "" {
		messageID = newMessageID()
	}
	return ChatMessageResponse{
		MessageID: messageID, Status: string(result.Status), Channel: result.Channel,
		Capabilities: ChatCapabilities{FollowUp: true},
	}, true, nil
}

// resolveSessionItem resolves a captain session id or provider session id to
// the one session it names: a root's captain id names the root rather than its
// subagents, and duplicate records of one provider session collapse to the
// richest.
func resolveSessionItem(ctx context.Context, id string) (SessionGetItem, error) {
	result, err := RunSessionGet(ctx, SessionGetOptions{ID: id})
	if err != nil {
		return SessionGetItem{}, err
	}
	rows := make([]sessionRowIdentity, len(result.Sessions))
	for i, item := range result.Sessions {
		rows[i] = sessionRowIdentity{ID: item.CaptainID, RootID: item.RootSessionID}
	}
	if isThreadExpansion(id, rows) {
		return result.Sessions[0], nil
	}
	return selectResumeSession(result.Sessions)
}

func selectResumeSession(items []SessionGetItem) (SessionGetItem, error) {
	if len(items) == 0 {
		return SessionGetItem{}, newChatError(http.StatusNotFound, "unknown session")
	}
	providerID := strings.TrimSpace(items[0].ProviderSessionID)
	selected := items[0]
	for _, item := range items[1:] {
		if providerID == "" || strings.TrimSpace(item.ProviderSessionID) != providerID {
			return SessionGetItem{}, newChatError(http.StatusConflict, "session id is ambiguous")
		}
		if resumeSessionScore(item) > resumeSessionScore(selected) {
			selected = item
		}
	}
	return selected, nil
}

func resumeSessionScore(item SessionGetItem) int {
	score := 0
	if strings.TrimSpace(item.Summary.Model) != "" {
		score += 4
	}
	if strings.TrimSpace(item.Summary.ModelMode) != "" {
		score += 2
	}
	if strings.TrimSpace(item.Summary.CWD) != "" {
		score += 2
	}
	if item.DetailAvailable {
		score++
	}
	return score
}

// resumeMode is where a saved session continues. A transcript names the agent
// that wrote it, never the mode it ran under, so the mode is a deliberate choice
// rather than a recovered fact: the agent mode is the only one that can continue
// a session mid-thread.
const resumeMode = api.ModeAgent

func resumeSessionMessage(ctx context.Context, item SessionGetItem, request ChatMessageRequest) (ChatMessageResponse, error) {
	rendered, err := resumeRenderResult(ctx, item, request)
	if err != nil {
		return ChatMessageResponse{}, err
	}
	messageID := strings.TrimSpace(request.MessageID)
	if messageID == "" {
		messageID = newMessageID()
	}
	run, err := launchAsyncRun(promptLaunch{ID: item.CaptainID, Rendered: rendered, Chat: true})
	if err != nil {
		return ChatMessageResponse{}, err
	}
	if stream, ok := promptRuns.get(run.RunID); ok {
		stream.publish(userChatMessage(messageID, rendered.User))
	}
	return ChatMessageResponse{
		RunID: run.RunID, MessageID: messageID, Status: "started", Capabilities: run.Capabilities,
	}, nil
}

// resumeRenderResult validates that a saved session can continue and renders
// the run that continues it.
func resumeRenderResult(ctx context.Context, item SessionGetItem, request ChatMessageRequest) (PromptRenderResult, error) {
	if strings.TrimSpace(request.Text) == "" {
		return PromptRenderResult{}, newChatError(http.StatusBadRequest, "message text is required")
	}
	if strings.TrimSpace(item.ProviderSessionID) == "" {
		return PromptRenderResult{}, newChatError(http.StatusUnprocessableEntity, "session has no provider session id")
	}
	target := resumeTargetOf(item)
	if strings.TrimSpace(target.CWD) == "" {
		return PromptRenderResult{}, newChatError(http.StatusUnprocessableEntity, "session has no working directory")
	}
	provider, err := resumeProvider(target.Source)
	if err != nil {
		return PromptRenderResult{}, err
	}
	if request.Mode != "" && api.RuntimeMode(request.Mode) != resumeMode {
		return PromptRenderResult{}, newChatError(http.StatusUnprocessableEntity,
			fmt.Sprintf("session source %s must resume on the %s mode", target.Source, resumeMode))
	}
	if request.PermissionMode != "" && !slices.Contains(api.SupportedPermissionModes(provider, resumeMode), request.PermissionMode) {
		return PromptRenderResult{}, newChatError(http.StatusUnprocessableEntity,
			fmt.Sprintf("permission mode %q is not supported by %s", request.PermissionMode, api.RuntimeOf(provider, resumeMode)))
	}
	model := strings.TrimSpace(request.Model)
	if model == "" {
		model = strings.TrimSpace(target.Model)
	}
	if model == "" {
		return PromptRenderResult{}, newChatError(http.StatusUnprocessableEntity, "session has no model")
	}
	setup, err := resumeSetup(ctx, item, resumeSetupOptions{CWD: target.CWD, Recovery: request.Worktree})
	if err != nil {
		return PromptRenderResult{}, err
	}
	modelSpec := api.Model{
		Name: model, Provider: provider, Mode: resumeMode, Effort: api.Effort(item.Summary.ReasoningEffort),
	}
	req := api.Spec{
		Model: modelSpec, Prompt: api.Prompt{User: strings.TrimSpace(request.Text)},
		SessionID: item.ProviderSessionID, Permissions: api.Permissions{Mode: request.PermissionMode},
		Setup: setup,
	}
	return PromptRenderResult{
		Name: "resume " + item.CaptainID, Model: model, Provider: provider.Name, Mode: string(resumeMode),
		User: req.Prompt.User, Input: req,
		Config: ai.Config{Model: modelSpec, SessionID: item.ProviderSessionID},
	}, nil
}

// sessionResumeTarget is what a saved session continues from: the provider
// that wrote its transcript, the directory that transcript ran in, and its model.
type sessionResumeTarget struct {
	Source, CWD, Model string
}

// resumeTargetOf reads the resume target from the transcript row a
// launcher-owned session executed in, and from the session itself otherwise. A
// launcher row names its launcher as the source and the repository root as its
// directory, neither of which can continue the provider's session.
func resumeTargetOf(item SessionGetItem) sessionResumeTarget {
	if item.Execution == nil {
		return sessionResumeTarget{Source: item.Summary.Source, CWD: item.Summary.CWD, Model: item.Summary.Model}
	}
	return sessionResumeTarget{
		Source: item.Execution.Source, CWD: item.Execution.CWD,
		Model: firstNonEmpty(item.Execution.Model, item.Summary.Model),
	}
}

// resumePermissionModes lists the postures a saved session from source may
// continue under; none when the source cannot be resumed.
func resumePermissionModes(source string) []api.PermissionMode {
	provider, err := resumeProvider(source)
	if err != nil {
		return nil
	}
	return api.SupportedPermissionModes(provider, resumeMode)
}

// resumeProvider maps a transcript source onto the provider that wrote it. The
// mode is NOT recoverable from a transcript — see resumeMode.
func resumeProvider(source string) (*api.ModelProvider, error) {
	for _, p := range api.Providers() {
		if p.AgentName == strings.ToLower(strings.TrimSpace(source)) {
			return p, nil
		}
	}
	return nil, newChatError(http.StatusUnprocessableEntity, "session source is not resumable")
}

func userChatMessage(messageID, text string) session.Message {
	return session.Message{
		ID: messageID, Role: "user",
		Parts: []session.Part{{Type: session.PartText, Text: text}},
	}
}

func newMessageID() string { return uuid.NewString() }

func decodeChatRequest(w http.ResponseWriter, r *http.Request, target any) bool {
	if err := readChatRequest(r, target); err != nil {
		writeChatError(w, err)
		return false
	}
	return true
}

// readChatRequest strictly decodes a JSON request body; a malformed body or an
// unknown field is a 400.
func readChatRequest(r *http.Request, target any) error {
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return newChatError(http.StatusBadRequest, "invalid request: "+err.Error())
	}
	return nil
}

func writeChatError(w http.ResponseWriter, err error) {
	var target chatHTTPError
	switch {
	case errors.As(err, &target) && target.fields != nil:
		writeSessionError(w, target.status, target.Error(), target.fields)
	case errors.As(err, &target):
		http.Error(w, target.Error(), target.status)
	default:
		http.Error(w, err.Error(), sessionErrorStatus(err))
	}
}

func writeChatJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(value); err != nil {
		log.Errorf("write chat response: %v", err)
	}
}
