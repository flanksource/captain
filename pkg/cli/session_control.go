package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/control"
)

type SessionRequestsOptions struct {
	ID string `args:"true" help:"Captain session ID or provider session ID of a session captain runs"`
}

// SessionRequestsResponse is GET /api/captain/sessions/{id}/requests.
type SessionRequestsResponse struct {
	Requests []control.Pending `json:"requests"`
}

// RunSessionRequests lists the approvals and questions a session captain runs
// is waiting on, read from its control socket.
func RunSessionRequests(ctx context.Context, opts SessionRequestsOptions) (SessionRequestsResponse, error) {
	client, err := sessionControlClient(ctx, opts.ID)
	if err != nil {
		return SessionRequestsResponse{}, err
	}
	pending, err := client.Pending(ctx)
	if err != nil {
		return SessionRequestsResponse{}, controlError(err)
	}
	if pending == nil {
		pending = []control.Pending{}
	}
	return SessionRequestsResponse{Requests: pending}, nil
}

type SessionAnswerOptions struct {
	ID        string   `args:"true" help:"Captain session ID or provider session ID of a session captain runs"`
	Request   string   `flag:"request" help:"Pending request id, from 'captain sessions requests'"`
	Allow     bool     `flag:"allow" help:"Approve the request; without it the request is denied"`
	Message   string   `flag:"message" help:"On a denial, the reason fed back to the agent"`
	Interrupt bool     `flag:"interrupt" help:"On a denial of an interruptible request, also end the turn"`
	Scope     string   `flag:"scope" help:"Widen an approval to the turn or session, where the request offers it"`
	Answers   []string `flag:"answer" help:"A question's answer as INDEX=VALUE (1-based); repeat an index to pick several options"`
	Input     string   `flag:"input" help:"Approve with this JSON object as the tool's updated input (an elicitation form's content)"`
}

// SessionAnswerResponse is POST /api/captain/sessions/{id}/requests/{request}/answer.
type SessionAnswerResponse struct {
	Request  string `json:"request"`
	Answered bool   `json:"answered"`
}

// RunSessionAnswer answers one pending approval or question of a session
// captain runs, over its control socket.
func RunSessionAnswer(ctx context.Context, opts SessionAnswerOptions) (SessionAnswerResponse, error) {
	if strings.TrimSpace(opts.Request) == "" {
		return SessionAnswerResponse{}, newChatError(http.StatusBadRequest, "--request is required: list them with 'captain sessions requests'")
	}
	decision, err := opts.decision()
	if err != nil {
		return SessionAnswerResponse{}, newChatError(http.StatusBadRequest, err.Error())
	}
	return answerSessionRequest(ctx, opts.ID, opts.Request, decision)
}

func answerSessionRequest(ctx context.Context, id, request string, decision api.ApprovalDecision) (SessionAnswerResponse, error) {
	client, err := sessionControlClient(ctx, id)
	if err != nil {
		return SessionAnswerResponse{}, err
	}
	if err := client.Answer(ctx, request, decision); err != nil {
		return SessionAnswerResponse{}, controlError(err)
	}
	return SessionAnswerResponse{Request: request, Answered: true}, nil
}

func (opts SessionAnswerOptions) decision() (api.ApprovalDecision, error) {
	decision := api.ApprovalDecision{
		Allow: opts.Allow, Message: opts.Message, Interrupt: opts.Interrupt, Scope: api.ApprovalScope(opts.Scope),
	}
	if len(opts.Answers) > 0 && opts.Input != "" {
		return decision, errors.New("--answer and --input both replace the tool input; pass one")
	}
	if !opts.Allow && (len(opts.Answers) > 0 || opts.Input != "") {
		return decision, errors.New("--answer and --input approve the request; add --allow")
	}
	if opts.Input != "" {
		if err := json.Unmarshal([]byte(opts.Input), &decision.UpdatedInput); err != nil {
			return decision, fmt.Errorf("--input must be a JSON object: %w", err)
		}
	}
	if len(opts.Answers) > 0 {
		answers, err := parseAnswers(opts.Answers)
		if err != nil {
			return decision, err
		}
		decision.UpdatedInput = map[string]any{"answers": answers}
	}
	return decision, nil
}

// parseAnswers turns INDEX=VALUE pairs into the answers map a question
// decision carries: one value per index, or a list when an index repeats.
func parseAnswers(pairs []string) (map[string]any, error) {
	answers := map[string]any{}
	for _, pair := range pairs {
		index, value, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(index) == "" {
			return nil, fmt.Errorf("--answer %q: want INDEX=VALUE", pair)
		}
		switch existing := answers[index].(type) {
		case nil:
			answers[index] = value
		case string:
			answers[index] = []string{existing, value}
		case []string:
			answers[index] = append(existing, value)
		}
	}
	return answers, nil
}

// sessionControlClient finds the control socket a live captain host recorded
// for the session. A session without one — not run by captain, or no longer
// running — is a 409.
func sessionControlClient(ctx context.Context, id string) (control.Client, error) {
	item, err := resolveSessionItem(ctx, id)
	if err != nil {
		return control.Client{}, err
	}
	if item.ProviderSessionID == "" {
		return control.Client{}, newChatError(http.StatusUnprocessableEntity, fmt.Sprintf("session %s has no provider session id", item.CaptainID))
	}
	store, err := sessionDeliverer.StateStore()
	if err != nil {
		return control.Client{}, err
	}
	client, err := control.Discover(store, item.ProviderSessionID)
	if err != nil {
		return control.Client{}, newChatError(http.StatusConflict, err.Error())
	}
	return client, nil
}

// controlError maps a refusal from the session onto the status a host acts on.
func controlError(err error) error {
	var refused *control.Error
	switch {
	case errors.Is(err, control.ErrUnavailable):
		return newChatError(http.StatusConflict, err.Error())
	case !errors.As(err, &refused):
		return newChatError(http.StatusBadGateway, err.Error())
	case refused.Code == control.CodeNotPending:
		return newChatError(http.StatusNotFound, err.Error())
	case refused.Code == control.CodeInvalid:
		return newChatError(http.StatusUnprocessableEntity, err.Error())
	case refused.Code == control.CodeNoActiveTurn:
		return newChatError(http.StatusConflict, err.Error())
	}
	return newChatError(http.StatusBadGateway, err.Error())
}

func handleSessionRequests(w http.ResponseWriter, r *http.Request) {
	response, err := RunSessionRequests(r.Context(), SessionRequestsOptions{ID: r.PathValue("id")})
	if err != nil {
		writeChatError(w, err)
		return
	}
	writeChatJSON(w, http.StatusOK, response)
}

func handleSessionAnswer(w http.ResponseWriter, r *http.Request) {
	var decision api.ApprovalDecision
	if !decodeChatRequest(w, r, &decision) {
		return
	}
	response, err := answerSessionRequest(r.Context(), r.PathValue("id"), r.PathValue("request"), decision)
	if err != nil {
		writeChatError(w, err)
		return
	}
	writeChatJSON(w, http.StatusOK, response)
}
