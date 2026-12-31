package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	aitools "github.com/flanksource/captain/pkg/ai/tools"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/commons/logger"
	"github.com/google/uuid"
)

var serviceLog = logger.GetLogger("aichat")

// ThreadStoreProvider supplies the request-scoped thread store. Applications
// that can serve more than one database resolve it per request; a fixed store
// is expressed as a provider that ignores the context.
type ThreadStoreProvider interface {
	ThreadStore(context.Context) (ThreadStore, error)
}

type ThreadStoreProviderFunc func(context.Context) (ThreadStore, error)

func (f ThreadStoreProviderFunc) ThreadStore(ctx context.Context) (ThreadStore, error) {
	return f(ctx)
}

// FixedThreadStore adapts a single store to the provider interface.
func FixedThreadStore(store ThreadStore) ThreadStoreProvider {
	return ThreadStoreProviderFunc(func(context.Context) (ThreadStore, error) { return store, nil })
}

// ServiceOptions injects every application-owned chat dependency. A nil
// Resolver uses Captain's canonical model/provider resolver.
type ServiceOptions struct {
	Resolver       Resolver
	ProviderConfig ProviderConfigSource
	Profile        RuntimeProfileProvider
	Tools          ToolProvider
	MCP            ToolProvider
	Attachments    AttachmentResolver
	Threads        ThreadStoreProvider
	Authority      ExecutionAuthority
	// ToolStrategies is how this deployment reads a tool's own facts when no rule
	// mentions it, weakest first. Nil takes api.DefaultStrategies (HTTP method,
	// then safety hints). It is one chain for every tool source rather than one
	// per provider, so two tools stating the same facts cannot be answered
	// differently according to which provider loaded them.
	ToolStrategies []api.PermissionStrategy
	// ToolPolicy is the rule list this deployment installs beneath every turn —
	// its group baselines and app-wide overrides. It sits under the per-turn
	// preferences and rules, and applies to every tool source at once, which is
	// what keeps the served catalog and the executor from answering differently
	// for the same tool.
	ToolPolicy api.PermissionPolicy
}

// Service is Captain's AI SDK-compatible HTTP chat service.
type Service struct {
	queues   sync.Map
	options  ServiceOptions
	resolver Resolver
	activeMu sync.Mutex
	active   map[string]*activeTurn
	pending  map[string]struct{}
}

func NewService(options ServiceOptions) *Service {
	resolver := options.Resolver
	if resolver == nil {
		resolver = captainResolver{}
	}
	return &Service{
		options: options, resolver: resolver,
		active: map[string]*activeTurn{}, pending: map[string]struct{}{},
	}
}

// resolveOptions layers one turn's tool authority onto the deployment's. It is
// shared by the chat turn and the approval resume so a tool that survived
// resolution once resolves identically when the approved call continues.
func (s *Service) resolveOptions(prefs api.ToolPreferences, policy api.PermissionPolicy) aitools.ResolveOptions {
	return aitools.ResolveOptions{
		Base:        s.options.ToolPolicy,
		Preferences: prefs,
		Policy:      policy,
		Strategies:  s.options.ToolStrategies,
	}
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	s.RegisterChat(mux)
	mux.HandleFunc("GET /api/chat/models", s.handleModels)
	mux.HandleFunc("GET /api/chat/runtimes", s.handleRuntimes)
	s.registerThreadRoutes(mux)
	return mux
}

// RegisterChat mounts generation and configuration for hosts that provide their own catalogs.
func (s *Service) RegisterChat(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/chat", s.handleChat)
	s.registerToolRoutes(mux)
	s.registerRuntimeProfileRoutes(mux)
}

func (s *Service) handleChat(w http.ResponseWriter, request *http.Request) {
	var chat ChatRequest
	if err := json.NewDecoder(request.Body).Decode(&chat); err != nil {
		http.Error(w, fmt.Sprintf("invalid chat request: %v", err), http.StatusBadRequest)
		return
	}
	ctx := request.Context()
	if chat.ThreadID != "" {
		ctx = context.WithoutCancel(ctx)
	}
	out := &chatOutcome{}
	if err := s.executeChat(ctx, chat, w, out); err != nil {
		http.Error(w, err.Error(), requestErrorStatus(err))
		return
	}
	if out.success && chat.ThreadID != "" {
		s.drainPrompts(ctx, chat.ThreadID)
	}
}

type chatOutcome struct {
	alreadyRecorded bool
	expiresAt       *time.Time
	onDispatch      func(UIMessage) error
	streamStarted   bool
	onAccepted      func(UIMessage) error
	success         bool
}

func (o *chatOutcome) observe(event api.Event) {
	o.success = event.Kind == api.EventResult && event.Success && event.ToolApproval == nil
}

func (s *Service) executeChat(ctx context.Context, chat ChatRequest, w http.ResponseWriter, out *chatOutcome) error {
	var deadline *time.Timer
	if out.expiresAt != nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithCancel(ctx)
		defer cancel()
		deadline = time.AfterFunc(time.Until(*out.expiresAt), cancel)
		defer deadline.Stop()
	}
	turnID, err := chatTurnID(chat)
	if err != nil {
		return RequestError(http.StatusBadRequest, err.Error())
	}
	selection := make([]RuntimeProfileOption, 0, 2)
	if chat.Presets != nil {
		selection = append(selection, WithRuntimePresets(chat.Presets))
	}
	if strings.TrimSpace(chat.RuntimeProfile) != "" {
		serviceLog.Warnf("%s", api.RuntimeProfileDeprecationWarning)
		if w != nil {
			w.Header().Set("Warning", `299 Captain "`+api.RuntimeProfileDeprecationWarning+`"`)
		}
		selection = append(selection, WithRuntimeProfileRef(chat.RuntimeProfile))
	}
	profile, err := s.runtimeProfile(ctx, selection...)
	if err != nil {
		return RequestError(runtimeProfileStatus(err), fmt.Sprintf("load chat runtime profile: %v", err))
	}
	reserved := false
	if chat.ThreadID != "" {
		if err := s.reserveThread(chat.ThreadID); err != nil {
			return RequestError(http.StatusConflict, err.Error())
		}
		reserved = true
		defer func() {
			if reserved {
				s.releaseThreadReservation(chat.ThreadID)
			}
		}()
	}
	thread, err := s.resolveThreadSession(ctx, &chat)
	if err != nil {
		return RequestError(requestErrorStatus(err), err.Error())
	}
	if err := validateThreadTurn(chat, thread); err != nil {
		return RequestError(http.StatusBadRequest, err.Error())
	}
	if out.alreadyRecorded {
		incoming := chat.Messages[0]
		i := slices.IndexFunc(thread.Messages, func(msg UIMessage) bool {
			return msg.ID == incoming.ID && msg.Role == "user" && reflect.DeepEqual(msg.Parts, incoming.Parts)
		})
		if i < 0 {
			return fmt.Errorf("queued message %q no longer matches the recorded input", incoming.ID)
		}
		thread.Messages = slices.Delete(slices.Clone(thread.Messages), i, i+1)
	}
	if err := bindAuthoritativeHistory(&chat, thread); err != nil {
		return RequestError(requestErrorStatus(err), err.Error())
	}
	var attachments map[partLocation]api.AttachmentRef
	if chat.ToolApproval == nil {
		attachments, err = s.resolveAttachments(ctx, chat.Messages)
		if err != nil {
			return RequestError(http.StatusBadRequest, err.Error())
		}
	}
	resolved, err := requestSpec(chat, profile, attachments)
	if err != nil {
		return RequestError(http.StatusBadRequest, err.Error())
	}
	for _, warning := range resolved.Warnings {
		serviceLog.Warnf("%s", warning)
	}
	spec := resolved.Spec
	set, err := s.loadTools(ctx)
	if err != nil {
		return RequestError(http.StatusInternalServerError, err.Error())
	}
	definitions, err := aitools.ResolveDefinitions(set.Definitions, s.resolveOptions(spec.ToolPreferences, spec.ToolPolicy))
	if err != nil {
		return RequestError(http.StatusBadRequest, err.Error())
	}
	// Bound to this thread and appended after resolution: the conversation's own
	// name is not a preference the user manages. Chats that carry no caller tools
	// at all stay that way — they are named from their opening message instead.
	if chat.ThreadID != "" && len(definitions) > 0 && s.options.Threads != nil {
		definitions = append(definitions, s.conversationTools(chat.ThreadID, set.Definitions, spec, "")...)
		appendSessionTitleInstruction(&spec)
	}
	config := profile.ProviderConfig
	config.Model = spec.Model
	config.Budget = spec.Budget
	config.SessionID = spec.SessionID
	config.CaptainSessionID = chat.ThreadID
	config.Tools = definitions
	config, err = s.prepareProviderConfig(ctx, config)
	if err != nil {
		return RequestError(http.StatusServiceUnavailable, err.Error())
	}
	if err := refuseUnappliedSandbox(spec, config); err != nil {
		return err
	}
	spec.Model = config.Model
	resolved.Spec = spec
	if err := enforceThreadRuntime(thread, config.Model); err != nil {
		return RequestError(requestErrorStatus(err), err.Error())
	}
	var execution Execution
	var callerToolEvents <-chan api.Event
	if s.options.Authority != nil && chat.ThreadID != "" {
		if out.onAccepted != nil {
			// A failed startup closes the execution. Each retry needs its own
			// execution identity while the submitted message ID stays stable.
			turnID = uuid.NewString()
		}
		title := ""
		if thread != nil {
			title = thread.Title
		}
		execution, err = s.options.Authority.Begin(ctx, ExecutionRequest{
			ThreadID: chat.ThreadID, RequestID: turnID, Title: title,
			ExpectedThreadUpdatedAt: thread.UpdatedAt,
			Spec:                    spec, Profile: resolved, Definitions: definitions,
			Dimensions: profile.Dimensions,
		})
		if err != nil {
			status := http.StatusInternalServerError
			if errors.Is(err, database.ErrOpenChatTurn) || errors.Is(err, database.ErrSessionConflict) ||
				errors.Is(err, ErrThreadRuntimeConflict) {
				status = http.StatusConflict
			}
			return RequestError(status, fmt.Sprintf("admit chat execution: %v", err))
		}
		defer closeExecution(execution)
		turnID = execution.TurnID()
		if chat.Trigger == "submit-message" && chat.MessageID == "" && len(chat.Messages) > 0 {
			chat.Messages[len(chat.Messages)-1].TurnID = turnID
		}
		config.CaptainSessionID = execution.CaptainSessionID()
		config.CallerTools = execution.CallerTools()
		if config.CallerTools != nil {
			callerToolEvents = execution.Events()
		}
	}
	if len(definitions) > 0 && config.Model.Mode == api.ModeAgent &&
		(execution == nil || config.CallerTools == nil) {
		return RequestError(http.StatusServiceUnavailable, "agent caller tools require an authoritative Captain execution")
	}
	provider, err := s.resolver.Provider(ctx, config)
	if err != nil {
		return RequestError(http.StatusServiceUnavailable, err.Error())
	}
	defer func() {
		if closeErr := closeProvider(provider); closeErr != nil {
			serviceLog.Errorf("close chat provider: %v", closeErr)
		}
	}()
	if len(definitions) > 0 {
		capability, ok := api.ProviderAs[api.ToolCapableProvider](provider)
		if !ok || !capability.SupportsCallerTools() {
			return RequestError(http.StatusBadRequest, fmt.Sprintf("runtime %s does not support caller tools", provider.GetRuntime()))
		}
	}
	streamContext, cancel := context.WithCancel(ctx)
	defer cancel()
	var active *activeTurn
	if chat.ThreadID != "" {
		active = newActiveTurn(streamContext, provider, execution, cancel)
		active.id = turnID
		active.request = chat
		active.request.Messages = nil
		active.request.SendNow = false
		if err := s.registerActiveTurn(chat.ThreadID, active); err != nil {
			return RequestError(http.StatusConflict, err.Error())
		}
		reserved = false
		defer s.unregisterActiveTurn(chat.ThreadID, active)
	}
	if deadline != nil {
		if err := out.onDispatch(chat.Messages[len(chat.Messages)-1]); err != nil {
			return err
		}
		if !deadline.Stop() || !time.Now().Before(*out.expiresAt) {
			return context.DeadlineExceeded
		}
	} else if err := s.persistIncoming(ctx, chat, config.Model); err != nil {
		return RequestError(requestErrorStatus(err), err.Error())
	}
	events, err := provider.ExecuteStream(streamContext, spec)
	if err != nil {
		return RequestError(http.StatusBadGateway, err.Error())
	}
	out.streamStarted = true
	runtime := func() api.Model { return providerRuntime(provider, config.Model) }
	terminalMetadata := terminalMetadataContext{
		CaptainSessionID:  config.CaptainSessionID,
		ProviderSessionID: config.SessionID,
		ThreadID:          chat.ThreadID,
		TurnID:            turnID,
		Runtime:           runtime,
	}
	events = s.bindThreadRuntime(streamContext, chat.ThreadID, execution, runtime, events)
	events = mergeExecutionEvents(streamContext, events, callerToolEvents, definitions)
	if active != nil {
		active.awaitingReceipt.Store(out.onAccepted != nil)
		active.ready.Store(true)
		events = active.stream(events)
	}
	events = observeExecutionEvents(streamContext, execution, events)
	costs := &TurnCosts{}
	persisted := s.persistedEvents(streamContext, persistedEventOptions{
		onAccepted: out.onAccepted, active: active,
		Request: chat, TurnID: turnID, Model: config.Model, Runtime: runtime, Costs: costs, Execution: execution,
		terminalMetadata: terminalMetadata,
	}, events)
	if w == nil {
		for event := range persisted {
			out.observe(event)
			if event.Kind == api.EventError {
				return fmt.Errorf("queued prompt: %s", event.Error)
			}
		}
		return nil
	}
	writer, err := NewSSEWriter(w)
	if err != nil {
		return RequestError(http.StatusInternalServerError, err.Error())
	}
	if err := WriteEventStream(writer, persisted, EventStreamOptions{
		onTerminal:       out.observe,
		ToolApproval:     chat.ToolApproval,
		MessageID:        assistantMessageID(chat, turnID),
		Costs:            costs,
		terminalMetadata: terminalMetadata,
	}); err != nil {
		serviceLog.Errorf("stream chat response: %v", err)
		if chat.ThreadID != "" {
			for event := range persisted {
				out.observe(event)
			}
		}
	}
	return nil
}

func assistantMessageID(request ChatRequest, turnID string) string {
	if request.MessageID != "" {
		return request.MessageID
	}
	if turnID != "" {
		return turnID + "-assistant"
	}
	return ""
}

func chatTurnID(request ChatRequest) (string, error) {
	if request.ThreadID == "" {
		return "", nil
	}
	if request.ID != request.ThreadID {
		return "", fmt.Errorf("chat id %q must match threadId %q", request.ID, request.ThreadID)
	}
	switch request.Trigger {
	case "submit-message":
		if request.MessageID != "" {
			return "", fmt.Errorf(
				"submit-message cannot include messageId %q; resolve approvals through /api/chat/sessions/{id}/approvals/{approvalID}",
				request.MessageID,
			)
		}
		if len(request.Messages) == 0 {
			return "", fmt.Errorf("submit-message requires a final user message")
		}
		last := request.Messages[len(request.Messages)-1]
		if !strings.EqualFold(last.Role, string(api.RoleUser)) {
			return "", fmt.Errorf("submit-message must end with a user message")
		}
		if last.ID == "" {
			return "", fmt.Errorf("submit-message final user message requires an id")
		}
		return last.ID, nil
	case "regenerate-message":
		if request.MessageID == "" {
			return "", fmt.Errorf("regenerate-message requires messageId")
		}
		return request.MessageID + ":" + uuid.NewString(), nil
	default:
		return "", fmt.Errorf("unsupported chat trigger %q", request.Trigger)
	}
}

func validateThreadTurn(request ChatRequest, thread *Thread) error {
	if request.Trigger != "regenerate-message" || thread == nil {
		return nil
	}
	if len(thread.Messages) == 0 {
		return fmt.Errorf("regenerate-message messageId %q has no persisted assistant message", request.MessageID)
	}
	last := thread.Messages[len(thread.Messages)-1]
	if !strings.EqualFold(last.Role, string(api.RoleAssistant)) || last.ID != request.MessageID {
		return fmt.Errorf("regenerate-message messageId %q must match the final persisted assistant message", request.MessageID)
	}
	return nil
}

func (s *Service) resolveThreadSession(ctx context.Context, request *ChatRequest) (*Thread, error) {
	if request.ThreadID == "" {
		return nil, nil
	}
	store, err := s.threads(ctx)
	if err != nil {
		return nil, err
	}
	if _, ok := store.(*DatabaseThreadStore); ok {
		if err := uuid.Validate(request.ThreadID); err != nil {
			return nil, fmt.Errorf("invalid chat session ID: %w", err)
		}
	}
	q := s.prompts(store, request.ThreadID)
	q.mu.Lock()
	err = q.repair(ctx)
	q.mu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("repair accepted prompts: %w", err)
	}
	thread, err := store.Get(ctx, request.ThreadID)
	if err != nil {
		return nil, err
	}
	provided := strings.TrimSpace(request.ProviderSessionID)
	if provided != "" && provided != thread.ProviderSessionID {
		return nil, requestError{status: http.StatusConflict, text: fmt.Sprintf(
			"provider session ID %q does not match thread %q binding", provided, thread.ProviderSessionID,
		)}
	}
	request.ProviderSessionID = thread.ProviderSessionID
	return thread, nil
}

func bindAuthoritativeHistory(request *ChatRequest, thread *Thread) error {
	if thread == nil {
		return nil
	}
	switch request.Trigger {
	case "submit-message":
		incoming := request.Messages[len(request.Messages)-1]
		for _, persisted := range thread.Messages {
			if persisted.ID != "" && persisted.ID == incoming.ID {
				return requestError{status: http.StatusConflict, text: fmt.Sprintf(
					"chat message %q is already persisted in thread %s", incoming.ID, thread.ID,
				)}
			}
		}
		request.Messages = append(append([]UIMessage(nil), thread.Messages...), incoming)
	case "regenerate-message":
		request.Messages = append([]UIMessage(nil), thread.Messages[:len(thread.Messages)-1]...)
		for _, part := range thread.Messages[len(thread.Messages)-1].Parts {
			if part.Type == "data-abandoned-tools" {
				request.abandonmentMarkers = append(request.abandonmentMarkers, part)
			}
		}
	}
	return nil
}

func enforceThreadRuntime(thread *Thread, requested api.Model) error {
	if thread == nil || thread.Runtime == nil {
		return nil
	}
	for _, candidate := range requested.Candidates() {
		identity, err := threadRuntimeIdentity(candidate)
		if err != nil {
			return err
		}
		if !sameThreadRuntime(*thread.Runtime, identity) {
			return requestError{status: http.StatusConflict, text: fmt.Sprintf(
				"chat session runtime is locked to %s/%s, not %s/%s; fork the session to use a different model or mode",
				thread.Runtime.Runtime(), thread.Runtime.Model, identity.Runtime(), identity.Model,
			)}
		}
	}
	return nil
}

func providerRuntime(provider api.Provider, configured api.Model) api.Model {
	runtime := provider.GetRuntime()
	selectedProvider, _ := runtime.ModelProvider()
	selected := api.Model{Name: strings.TrimSpace(provider.GetModel()), Provider: selectedProvider, Mode: runtime.Mode}
	for _, candidate := range configured.Candidates() {
		identity, err := threadRuntimeIdentity(candidate)
		if err == nil && sameThreadRuntime(identity, api.RuntimeIdentityOf(selected)) {
			candidate.Name = identity.Model
			candidate.Mode = identity.Mode
			if p, ok := api.ProviderByName(identity.Provider); ok {
				candidate.Provider = p
			}
			return candidate
		}
	}
	return selected
}

// bindThreadRuntime stores the provider actually selected by fallback before
// later stages can bind its provider-session ID or account for its usage.
func (s *Service) bindThreadRuntime(
	ctx context.Context,
	threadID string,
	execution Execution,
	runtime func() api.Model,
	source <-chan api.Event,
) <-chan api.Event {
	if threadID == "" {
		return source
	}
	out := make(chan api.Event)
	go func() {
		defer close(out)
		bound := false
		var selected api.Model
		for event := range source {
			if !bound && event.Kind != api.EventError {
				selected = runtime()
				var err error
				if binder, ok := execution.(executionRuntimeBinder); ok {
					err = binder.BindRuntime(ctx, selected)
				} else {
					var store ThreadStore
					store, err = s.threads(ctx)
					if err == nil {
						err = store.SetRuntime(ctx, threadID, selected)
					}
				}
				if err != nil {
					sendEvent(ctx, out, api.Event{Kind: api.EventError, Error: err.Error(), Model: selected.Name})
					return
				}
				bound = true
			}
			if bound && event.Model == "" {
				event.Model = selected.Name
			}
			if !sendEvent(ctx, out, event) {
				return
			}
		}
	}()
	return out
}
