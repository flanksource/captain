package codexhome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/ai/provider/jsonrpc"
)

type Steering struct {
	Home, ThreadID, Text string
}

// Send returns false without an error only if the daemon did not accept input.
func (s Steering) Send(ctx context.Context) (bool, error) {
	if s.Home == "" {
		home, err := UserHome()
		if err != nil {
			return false, err
		}
		s.Home = home
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	sent := false
	err := withDaemon(ctx, s.Home, func(client *jsonrpc.Client) error {
		threads := make(map[string]string)
		if err := listLoadedPages(ctx, client, s.Home, threads); err != nil || threads[s.ThreadID] == "" {
			return err
		}
		raw, err := client.Call(ctx, "thread/turns/list", map[string]any{
			"threadId": s.ThreadID, "limit": 1, "sortDirection": "desc", "itemsView": "notLoaded",
		})
		if err != nil {
			return err
		}
		turnID, err := activeTurnID(raw)
		if err != nil || turnID == "" {
			return err
		}
		_, err = client.Call(ctx, "turn/steer", map[string]any{
			"threadId": s.ThreadID, "expectedTurnId": turnID,
			"input": []map[string]string{{"type": "text", "text": s.Text}},
		})
		sent = err == nil
		return err
	})
	if SteeringUnavailable(err) {
		return false, nil
	}
	return sent, err
}

func activeTurnID(raw json.RawMessage) (string, error) {
	var page struct{ Data []struct{ ID, Status string } }
	if err := json.Unmarshal(raw, &page); err != nil {
		return "", fmt.Errorf("thread/turns/list: %w", err)
	}
	if page.Data == nil {
		return "", errors.New("thread/turns/list: missing data")
	}
	if len(page.Data) == 0 {
		return "", nil
	}
	turn := page.Data[0]
	switch turn.Status {
	case "completed", "interrupted", "failed":
		return "", nil
	case "inProgress":
		if turn.ID == "" {
			return "", errors.New("thread/turns/list: missing active turn id")
		}
		return turn.ID, nil
	default:
		return "", fmt.Errorf("thread/turns/list: unknown turn status %q", turn.Status)
	}
}

// SteeringUnavailable distinguishes definite RPC rejections from lost replies.
func SteeringUnavailable(err error) bool {
	var rpc *jsonrpc.RPCError
	if !errors.As(err, &rpc) {
		return false
	}
	if rpc.Code == -32601 {
		return true
	}
	if rpc.Code != -32600 {
		return false
	}
	switch rpc.Message {
	case "no active turn to steer", "cannot steer a review turn", "cannot steer a compact turn":
		return true
	}
	return strings.HasPrefix(rpc.Message, "expected active turn id ")
}
