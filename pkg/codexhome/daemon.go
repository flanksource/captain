package codexhome

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/flanksource/clicky/jsonrpc"
	"github.com/google/uuid"
)

// LoadedThreads maps each loaded thread to the home used by codex queue.
func LoadedThreads(ctx context.Context) (map[string]string, error) {
	roots, err := SessionRoots()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	threads := make(map[string]string)
	for _, root := range roots {
		home := filepath.Dir(root)
		err := withDaemon(ctx, home, func(client *jsonrpc.Client) error {
			return listLoadedPages(ctx, client, home, threads)
		})
		if err != nil {
			return nil, fmt.Errorf("list Codex daemon threads in %s: %w", home, err)
		}
	}
	return threads, nil
}

func withDaemon(ctx context.Context, home string, run func(*jsonrpc.Client) error) error {
	socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
	if _, err := os.Stat(socket); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	conn, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{
		HTTPClient: &http.Client{Transport: transport},
	})
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) {
		return nil
	}
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	conn.SetReadLimit(jsonrpc.MaxFrameBytes)
	stream := &daemonStream{ctx: ctx, conn: conn}
	client := jsonrpc.New(jsonrpc.Options{Out: stream, In: stream, OmitVersion: true})
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	if err = initializeDaemon(ctx, client); err == nil {
		err = run(client)
	}
	if closeErr := conn.CloseNow(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
		err = errors.Join(err, closeErr)
	}
	if errors.Is(err, jsonrpc.ErrClosed) {
		return errors.Join(err, <-done)
	}
	return err
}

func initializeDaemon(ctx context.Context, client *jsonrpc.Client) error {
	init, err := client.Call(ctx, "initialize", map[string]any{"clientInfo": map[string]string{"name": "captain", "version": "1"}})
	if err != nil {
		return err
	}
	var info struct{ CodexHome string }
	if err := json.Unmarshal(init, &info); err != nil {
		return fmt.Errorf("initialize: %w", err)
	}
	if info.CodexHome == "" {
		return errors.New("initialize: missing codexHome")
	}
	return client.Notify("initialized", nil)
}

func listLoadedPages(ctx context.Context, client *jsonrpc.Client, home string, threads map[string]string) error {
	params := map[string]any{"limit": 100}
	seen := make(map[string]bool)
	for {
		raw, err := client.Call(ctx, "thread/loaded/list", params)
		if err != nil {
			return err
		}
		var page struct {
			Data       []string
			NextCursor *string
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return fmt.Errorf("thread/loaded/list: %w", err)
		}
		if page.Data == nil {
			return errors.New("thread/loaded/list: missing data")
		}
		for _, id := range page.Data {
			if err := uuid.Validate(id); err != nil {
				return fmt.Errorf("thread/loaded/list: invalid thread ID %q: %w", id, err)
			}
			if previous := threads[id]; previous != "" && previous != home {
				return fmt.Errorf("thread %s loaded in both %s and %s", id, previous, home)
			}
			threads[id] = home
		}
		if page.NextCursor == nil {
			return nil
		}
		cursor := *page.NextCursor
		if cursor == "" || seen[cursor] {
			return fmt.Errorf("thread/loaded/list: invalid or repeated cursor %q", cursor)
		}
		seen[cursor] = true
		params["cursor"] = cursor
	}
}

// The shared JSON-RPC client expects newline framing, the daemon one text frame per message.
type daemonStream struct {
	ctx     context.Context
	conn    *websocket.Conn
	pending bytes.Reader
}

func (s *daemonStream) Read(p []byte) (int, error) {
	if s.pending.Len() == 0 {
		_, msg, err := s.conn.Read(s.ctx)
		if err != nil {
			return 0, err
		}
		s.pending.Reset(append(msg, '\n'))
	}
	return s.pending.Read(p)
}

func (s *daemonStream) Write(p []byte) (int, error) {
	if err := s.conn.Write(s.ctx, websocket.MessageText, bytes.TrimSpace(p)); err != nil {
		return 0, err
	}
	return len(p), nil
}
