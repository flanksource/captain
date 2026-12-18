// Package clauderouter translates Claude Messages to Chat Completions for a single CLI invocation.
package clauderouter

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"
)

type Config struct {
	Model, Effort, APIKey, APIURL string
	ContextWindow                 int
}

type router struct {
	cfg   Config
	token string
}

type Server struct {
	server *http.Server
	done   chan error
	url    string
	route  router
}

func Start(ctx context.Context, cfg Config) (*Server, error) {
	if cfg.APIKey == "" || cfg.Model == "" || cfg.APIURL == "" || cfg.ContextWindow <= 0 {
		return nil, fmt.Errorf("missing router credentials, model, endpoint or context window")
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{url: "http://" + listener.Addr().String(), route: router{cfg: cfg, token: rand.Text()}, done: make(chan error, 1)}
	s.server = &http.Server{Handler: &s.route, ReadHeaderTimeout: 10 * time.Second, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { s.done <- s.server.Serve(listener) }()
	return s, nil
}

func (s *Server) Close() error {
	err := s.server.Close()
	if serveErr := <-s.done; !errors.Is(serveErr, http.ErrServerClosed) {
		return errors.Join(err, serveErr)
	}
	return err
}

func (s *Server) Environment(env []string) []string {
	out := make([]string, 0, len(env)+10)
	for _, item := range env {
		name, _, _ := strings.Cut(item, "=")
		if strings.HasPrefix(name, "ANTHROPIC_") || strings.HasPrefix(name, "CLAUDE_CODE_USE_") || name == "CLAUDE_CODE_OAUTH_TOKEN" || name == "SUBQ_API_KEY" {
			continue
		}
		out = append(out, item)
	}
	model := s.route.cfg.Model
	return append(out, "ANTHROPIC_BASE_URL="+s.url, "ANTHROPIC_AUTH_TOKEN="+s.route.token,
		"ANTHROPIC_MODEL="+model, "ANTHROPIC_DEFAULT_HAIKU_MODEL="+model, "ANTHROPIC_DEFAULT_SONNET_MODEL="+model, "ANTHROPIC_DEFAULT_OPUS_MODEL="+model,
		fmt.Sprintf("CLAUDE_CODE_MAX_CONTEXT_TOKENS=%d", s.route.cfg.ContextWindow),
		"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1", "ENABLE_TOOL_SEARCH=false")
}

func writeJSON(w http.ResponseWriter, status int, data object) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func failure(w http.ResponseWriter, status int, msg string) {
	kind := map[int]string{400: "invalid_request_error", 401: "authentication_error", 403: "permission_error", 404: "not_found_error", 413: "request_too_large", 429: "rate_limit_error", 529: "overloaded_error"}[status]
	if kind == "" {
		kind = "api_error"
	}
	writeJSON(w, status, object{"type": "error", "error": object{"type": kind, "message": msg}})
}

func (rt *router) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if rt.token == "" || r.Header.Get("Authorization") != "Bearer "+rt.token && r.Header.Get("X-Api-Key") != rt.token {
		failure(w, 401, "invalid router token")
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "HEAD /":
		w.WriteHeader(http.StatusOK)
	case "GET /v1/models":
		writeJSON(w, 200, object{"data": []object{{"type": "model", "id": rt.cfg.Model, "display_name": rt.cfg.Model}}, "has_more": false})
	case "POST /v1/messages", "POST /v1/messages/count_tokens":
		rt.messages(w, r)
	default:
		failure(w, 404, "unsupported Claude endpoint")
	}
}

func (rt *router) messages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 128<<20))
	if err != nil {
		failure(w, 413, err.Error())
		return
	}
	var req request
	if err = json.Unmarshal(body, &req); err != nil {
		failure(w, 400, err.Error())
		return
	}
	if r.URL.Path == "/v1/messages/count_tokens" {
		writeJSON(w, 200, object{"input_tokens": (len(body) + 3) / 4})
		return
	}
	payload, err := translate(req, rt.cfg)
	if err != nil {
		failure(w, 400, err.Error())
		return
	}
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(rt.cfg.APIURL, "/")+"/chat/completions", bytes.NewReader(payload))
	if err != nil {
		failure(w, 502, "invalid upstream URL")
		return
	}
	upstream.Header.Set("Authorization", "Bearer "+rt.cfg.APIKey)
	upstream.Header.Set("Content-Type", "application/json")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(upstream)
	if err != nil {
		failure(w, 502, err.Error())
		return
	}
	defer resp.Body.Close()
	rt.reply(w, resp, req.Stream)
}

func (rt *router) reply(w http.ResponseWriter, resp *http.Response, streaming bool) {
	if resp.StatusCode != 200 {
		status := resp.StatusCode
		if status < 400 {
			status = 502
		}
		var detail struct{ Error struct{ Message string } }
		msg := resp.Status
		if err := json.NewDecoder(io.LimitReader(resp.Body, 65536)).Decode(&detail); err == nil && detail.Error.Message != "" {
			msg += ": " + strings.ReplaceAll(detail.Error.Message, rt.cfg.APIKey, "[redacted]")
		}
		if retry := resp.Header.Get("Retry-After"); retry != "" {
			w.Header().Set("Retry-After", retry)
		}
		failure(w, status, msg)
		return
	}
	if streaming {
		if err := stream(w, resp.Body, rt.cfg.Model); err != nil {
			s := events{w: w}
			_ = s.emit("error", object{"error": object{"type": "api_error", "message": err.Error()}})
		}
		return
	}
	result, err := response(resp.Body, rt.cfg.Model)
	if err != nil {
		failure(w, 502, err.Error())
		return
	}
	writeJSON(w, 200, result)
}
