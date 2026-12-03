// Package amp reads and writes Amp orb threads through Amp's Threads HTTP API
// (https://ampcode.com/api/external) with a personal access token.
package amp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/credentials"
)

const ThreadURLPrefix = "https://ampcode.com/threads/"

const (
	// CredentialName is the key of the Amp token in captain's credential vault.
	CredentialName = "amp"
	// EnvAPIKey is the fallback for a token not saved in the vault.
	EnvAPIKey = "AMP_API_KEY"
)

// ResolveToken returns the Amp token saved by `captain configure amp`, or else
// the one in EnvAPIKey, with where it came from.
func ResolveToken() (credentials.Resolved, error) {
	vault, err := credentials.DefaultVault()
	if err != nil {
		return credentials.Resolved{}, err
	}
	return vault.Resolve(CredentialName, []string{EnvAPIKey}, os.Getenv)
}

var threadID = regexp.MustCompile(`^T-[A-Za-z0-9]+(-[A-Za-z0-9]+)*$`)

func ParseThreadRef(ref string) (string, error) {
	id := strings.TrimPrefix(strings.TrimSpace(ref), ThreadURLPrefix)
	if len(id) > 128 || !threadID.MatchString(id) {
		return "", fmt.Errorf("enter an Amp thread ID (T-…) or its ampcode.com thread URL")
	}
	return id, nil
}

type Thread struct {
	ID           string       `json:"id"`
	Title        string       `json:"title,omitempty"`
	CreatorID    string       `json:"creatorUserID,omitempty"`
	CreatedAt    time.Time    `json:"createdAt"`
	UpdatedAt    time.Time    `json:"updatedAt"`
	Archived     bool         `json:"archived,omitempty"`
	AgentState   *AgentState  `json:"agentState,omitempty"`
	Hostname     string       `json:"hostname,omitempty"`
	Repositories []Repository `json:"repositories,omitempty"`
}

// AgentState is what the thread's agent last reported: working, idle,
// awaiting_approval or error.
type AgentState struct {
	State     string    `json:"state"`
	UpdatedAt time.Time `json:"updatedAt"`
}

type Repository struct {
	URL string `json:"url"`
	Dir string `json:"dir,omitempty"`
}

// Message is one thread message. Amp documents only messageID, messageVersion
// and createdAt as stable; the rest follows the shape `amp threads export`
// writes, and is read leniently.
type Message struct {
	// ID is a number today; kept raw so a string ID also decodes.
	ID        json.RawMessage `json:"messageID"`
	Role      string          `json:"role"`
	CreatedAt time.Time       `json:"createdAt"`
	Content   []Block         `json:"content"`
	Usage     *Usage          `json:"usage,omitempty"`
	// State.StopReason ends an assistant turn unless it is tool_use.
	State *struct {
		StopReason string `json:"stopReason"`
	} `json:"state,omitempty"`
}

// IDString is the message ID without JSON quoting.
func (m Message) IDString() string { return strings.Trim(string(m.ID), `"`) }

type Block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	Signature string          `json:"signature,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"toolUseID,omitempty"`
	Run       *ToolRun        `json:"run,omitempty"`
	Source    *struct {
		URL string `json:"url"`
	} `json:"source,omitempty"`
}

type ToolRun struct {
	Status string          `json:"status"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type Usage struct {
	Model                    string `json:"model"`
	InputTokens              int    `json:"inputTokens"`
	OutputTokens             int    `json:"outputTokens"`
	CacheReadInputTokens     int    `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int    `json:"cacheCreationInputTokens"`
}

// CreateThreadRequest starts an orb thread in Project (an ID or
// namespace/name) with Message as its first user message.
type CreateThreadRequest struct {
	Project   string   `json:"project"`
	Message   string   `json:"message"`
	Title     string   `json:"title,omitempty"`
	AgentMode string   `json:"agentMode,omitempty"`
	Labels    []string `json:"labels,omitempty"`
}

type CreatedThread struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	AgentMode string `json:"agentMode"`
}

type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

func New(token string) *Client {
	return &Client{
		baseURL: "https://ampcode.com",
		token:   strings.TrimSpace(token),
		http: &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
	}
}

// Check confirms the token can list the account's threads.
func (c *Client) Check(ctx context.Context) error {
	_, err := c.ListThreads(ctx, time.Time{}, 1)
	return err
}

// ListThreads returns the account's threads, most recently updated first,
// stopping at the first thread last updated before since, or after limit
// threads when limit is positive.
func (c *Client) ListThreads(ctx context.Context, since time.Time, limit int) ([]Thread, error) {
	var threads []Thread
	seen := map[string]bool{}
	cursor := ""
	for {
		query := url.Values{"limit": {"100"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page struct {
			Threads []Thread `json:"threads"`
			Next    string   `json:"nextCursor"`
		}
		if err := c.request(ctx, http.MethodGet, "/api/v2/user/threads?"+query.Encode(), nil, http.StatusOK, &page); err != nil {
			return nil, fmt.Errorf("list Amp threads: %w", err)
		}
		for _, thread := range page.Threads {
			if thread.UpdatedAt.Before(since) || (limit > 0 && len(threads) >= limit) {
				return threads, nil
			}
			// Pages are offsets into a list that can shift while paging.
			if !seen[thread.ID] {
				seen[thread.ID] = true
				threads = append(threads, thread)
			}
		}
		if page.Next == "" || page.Next == cursor {
			return threads, nil
		}
		cursor = page.Next
	}
}

// Messages returns every message of a thread, oldest first.
func (c *Client) Messages(ctx context.Context, ref string) ([]Message, error) {
	id, err := ParseThreadRef(ref)
	if err != nil {
		return nil, err
	}
	var messages []Message
	cursor := ""
	for {
		query := url.Values{"limit": {"100"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		var page struct {
			Messages []Message `json:"messages"`
			Next     string    `json:"nextCursor"`
		}
		if err := c.request(ctx, http.MethodGet, "/api/v2/threads/"+id+"/messages?"+query.Encode(), nil, http.StatusOK, &page); err != nil {
			return nil, fmt.Errorf("read Amp thread %s: %w", id, err)
		}
		messages = append(messages, page.Messages...)
		if page.Next == "" || page.Next == cursor {
			return messages, nil
		}
		cursor = page.Next
	}
}

// Create starts an orb thread. Like Send, a failed or unconfirmed request is
// not retried: Amp's API has no idempotency key.
func (c *Client) Create(ctx context.Context, request CreateThreadRequest) (CreatedThread, error) {
	var created struct {
		Thread CreatedThread `json:"thread"`
	}
	if err := c.request(ctx, http.MethodPost, "/api/v2/threads", request, http.StatusCreated, &created); err != nil {
		return CreatedThread{}, fmt.Errorf("create Amp thread: %w", err)
	}
	if created.Thread.ID == "" {
		return CreatedThread{}, fmt.Errorf("create Amp thread is unconfirmed: invalid response")
	}
	return created.Thread, nil
}

// Send posts a follow-up user message to one of the account's orb threads and
// returns the accepted message ID. A busy agent answers it after its turn.
func (c *Client) Send(ctx context.Context, ref, message string) (string, error) {
	id, err := ParseThreadRef(ref)
	if err != nil {
		return "", err
	}
	var receipt struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
		MessageID json.RawMessage `json:"messageID"`
	}
	body := map[string]string{"message": message}
	if err := c.request(ctx, http.MethodPost, "/api/v2/threads/"+id+"/messages", body, http.StatusAccepted, &receipt); err != nil {
		return "", fmt.Errorf("send to Amp thread %s: %w", id, err)
	}
	messageID := strings.Trim(string(receipt.MessageID), `"`)
	if receipt.Thread.ID != id || messageID == "" || messageID == "null" {
		return "", fmt.Errorf("delivery to Amp thread %s is unconfirmed: invalid message receipt", id)
	}
	return messageID, nil
}

func (c *Client) request(ctx context.Context, method, path string, payload any, expected int, out any) error {
	if c.token == "" {
		return fmt.Errorf("no Amp access token: run `captain configure amp` or set %s", EnvAPIKey)
	}
	var body io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("unconfirmed Amp HTTP response: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != expected {
		return responseError(res.StatusCode, method == http.MethodPost)
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<20)).Decode(out); err != nil {
		return fmt.Errorf("unconfirmed Amp HTTP response: invalid JSON")
	}
	return nil
}

func responseError(status int, sending bool) error {
	switch status {
	case http.StatusUnauthorized:
		return fmt.Errorf("access token rejected by Amp (HTTP %d); create one at https://ampcode.com/settings/access-tokens", status)
	case http.StatusPaymentRequired:
		return fmt.Errorf("the Amp account is out of credits (HTTP %d)", status)
	case http.StatusForbidden:
		return fmt.Errorf("access denied by Amp (HTTP %d); the token needs amp.api:threads:write, amp.api:threads.meta:read and amp.api:threads.contents:read", status)
	case http.StatusNotFound:
		return fmt.Errorf("no accessible orb thread or project found in Amp (HTTP %d)", status)
	case http.StatusConflict:
		return fmt.Errorf("thread is archived in Amp (HTTP %d)", status)
	case http.StatusTooManyRequests:
		return fmt.Errorf("rate limit reached in Amp (HTTP %d)", status)
	default:
		if sending && status >= http.StatusInternalServerError {
			return fmt.Errorf("unconfirmed Amp request (HTTP %d)", status)
		}
		return fmt.Errorf("unexpected HTTP %d from Amp", status)
	}
}
