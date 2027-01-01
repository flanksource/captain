package aichat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/flanksource/captain/pkg/api"
)

// Admission selects the requested or persisted runtime before the host builds a profile.
// A request without a selected runtime leaves the default to that profile.
type Admission struct {
	MaxBytes  int64
	RuntimeOf func(context.Context, string) (*api.RuntimeIdentity, error)
	Admit     func(context.Context, ChatRequest, api.Model) (context.Context, error)
}

func (a Admission) Handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		message := isChatSessionMessage(r.URL.Path)
		if r.Method != http.MethodPost || r.URL.Path != "/api/chat" && !message {
			next.ServeHTTP(w, r)
			return
		}
		var err error
		body, readErr := io.ReadAll(http.MaxBytesReader(w, r.Body, a.MaxBytes))
		closeErr := r.Body.Close()
		var tooLarge *http.MaxBytesError
		if errors.As(readErr, &tooLarge) {
			http.Error(w, fmt.Sprintf("chat request is larger than %d bytes", tooLarge.Limit), http.StatusRequestEntityTooLarge)
			return
		}
		if readErr != nil {
			http.Error(w, fmt.Sprintf("read chat request: %v", errors.Join(readErr, closeErr)), http.StatusBadRequest)
			return
		}
		if closeErr != nil {
			http.Error(w, fmt.Sprintf("close chat request: %v", closeErr), http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		var request ChatRequest
		if message {
			request, err = queuedChatRequest(body)
		} else {
			err = json.Unmarshal(body, &request)
		}
		if err != nil {
			next.ServeHTTP(w, r)
			return
		}

		if message {
			request.ThreadID = strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/chat/sessions/"), "/message")
		}
		model, err := a.selected(r.Context(), request)
		if err != nil {
			http.Error(w, err.Error(), requestErrorStatus(err))
			return
		}
		ctx, err := a.Admit(r.Context(), request, model)
		if err != nil {
			http.Error(w, err.Error(), runtimeProfileStatus(err))
			return
		}
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (a Admission) selected(ctx context.Context, request ChatRequest) (api.Model, error) {
	if request.Runtime == nil && strings.TrimSpace(request.Model) == "" && request.ThreadID != "" {
		identity, err := a.RuntimeOf(ctx, request.ThreadID)
		if err != nil {
			return api.Model{}, err
		}
		if identity != nil {
			model := identity.ToModel()
			request.Runtime = &model
		}
	}
	model, err := chatModel(request)
	if err != nil {
		return api.Model{}, err
	}
	return model.Expand()
}

// isChatSessionMessage reports whether path is the route that queues a message
// for a chat, which captain then runs as a turn of its own.
func isChatSessionMessage(path string) bool {
	id, ok := strings.CutPrefix(path, "/api/chat/sessions/")
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, "/message")
	return ok && id != "" && !strings.Contains(id, "/")
}

// queuedChatRequest is the chat request a queued message becomes.
func queuedChatRequest(body []byte) (ChatRequest, error) {
	var input messageInput
	if err := json.Unmarshal(body, &input); err != nil {
		return ChatRequest{}, err
	}
	parts := append([]UIPart{{Type: "text", Text: input.Text}}, input.Files...)
	return ChatRequest{
		Messages: []UIMessage{{Role: "user", Parts: parts}}, Context: input.Context, ContextItems: input.ContextItems,
	}, nil
}
