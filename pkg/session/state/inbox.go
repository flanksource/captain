package state

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Channel is how a message reached the agent.
type Channel string

const (
	ChannelClaudeSocket Channel = "claude-socket"
	// ChannelControl is the control socket captain's own provider host serves.
	ChannelControl     Channel = "captain-control"
	ChannelHookContext Channel = "hook-context"
	ChannelWaiter      Channel = "waiter"
	ChannelCodexSteer  Channel = "codex-steer"
	ChannelCodexQueue  Channel = "codex-queue"
	ChannelCmuxMessage Channel = "cmux-message"
	// ChannelInbox is a message left queued in captain's inbox for the agent's
	// next prompt or waiter to pick up.
	ChannelInbox Channel = "captain-inbox"
)

// MessageState is derived from which inbox directory holds the message.
type MessageState string

const (
	MessageQueued    MessageState = "queued"
	MessageDelivered MessageState = "delivered"
	MessageRead      MessageState = "read"
)

// Message is one entry in a session's inbox. The inbox is a maildir under
// {Dir}/{session}.inbox: new/ holds queued messages, cur/ messages a consumer
// claimed and handed to the agent, done/ messages the agent is known to have
// read. Moving a file new→cur is a rename, so exactly one consumer wins it.
type Message struct {
	ID        string                     `json:"id"`
	From      string                     `json:"from"`
	Text      string                     `json:"text"`
	ReplyTo   string                     `json:"replyTo,omitempty"`
	Metadata  map[string]json.RawMessage `json:"metadata,omitempty"`
	CreatedAt time.Time                  `json:"createdAt"`
	Delivery  *Delivery                  `json:"delivery,omitempty"`
	ReadAt    *time.Time                 `json:"readAt,omitempty"`
	// State is set from the message's directory when read; it is not stored.
	State MessageState `json:"state,omitempty"`
}

type Delivery struct {
	Channel Channel   `json:"channel"`
	At      time.Time `json:"at"`
}

var inboxDirs = []struct {
	name  string
	state MessageState
}{{"new", MessageQueued}, {"cur", MessageDelivered}, {"done", MessageRead}}

// Enqueue adds a message to the session's inbox, assigning its id and time.
func (s Store) Enqueue(sessionID string, m Message) (Message, error) {
	if strings.TrimSpace(m.Text) == "" {
		return Message{}, errors.New("message text is required")
	}
	inbox, err := s.inboxPath(sessionID)
	if err != nil {
		return Message{}, err
	}
	m.ID = newMessageID()
	m.CreatedAt = time.Now()
	m.Delivery, m.ReadAt, m.State = nil, nil, ""
	if err := writeJSONAtomic(filepath.Join(inbox, "new", m.ID+".json"), m); err != nil {
		return Message{}, fmt.Errorf("queueing message for session %s: %w", sessionID, err)
	}
	m.State = MessageQueued
	return m, nil
}

// Claim takes one queued message for delivery over channel. won is false when
// another consumer already claimed it; that is not an error.
func (s Store) Claim(sessionID, messageID string, channel Channel) (Message, bool, error) {
	if err := validName("message id", messageID); err != nil {
		return Message{}, false, err
	}
	inbox, err := s.inboxPath(sessionID)
	if err != nil {
		return Message{}, false, err
	}
	queued := filepath.Join(inbox, "new", messageID+".json")
	claimed := filepath.Join(inbox, "cur", messageID+".json")
	if err := os.MkdirAll(filepath.Dir(claimed), 0o700); err != nil {
		return Message{}, false, err
	}
	if err := os.Rename(queued, claimed); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Message{}, false, nil
		}
		return Message{}, false, fmt.Errorf("claiming message %s: %w", messageID, err)
	}
	message, err := readMessage(claimed)
	if err != nil {
		return Message{}, false, err
	}
	message.Delivery = &Delivery{Channel: channel, At: time.Now()}
	if err := writeJSONAtomic(claimed, message); err != nil {
		return Message{}, false, err
	}
	message.State = MessageDelivered
	return message, true, nil
}

// ClaimPending claims every queued message this consumer wins, oldest first.
func (s Store) ClaimPending(sessionID string, channel Channel) ([]Message, error) {
	inbox, err := s.inboxPath(sessionID)
	if err != nil {
		return nil, err
	}
	ids, err := messageIDs(filepath.Join(inbox, "new"))
	if err != nil {
		return nil, err
	}
	var claimed []Message
	for _, id := range ids {
		message, won, err := s.Claim(sessionID, id, channel)
		if err != nil {
			return claimed, err
		}
		if won {
			claimed = append(claimed, message)
		}
	}
	return claimed, nil
}

// Release returns a claimed message to the queue, for a delivery that failed
// after the claim, so the next consumer can carry it.
func (s Store) Release(sessionID, messageID string) error {
	if err := validName("message id", messageID); err != nil {
		return err
	}
	inbox, err := s.inboxPath(sessionID)
	if err != nil {
		return err
	}
	claimed := filepath.Join(inbox, "cur", messageID+".json")
	message, err := readMessage(claimed)
	if err != nil {
		return err
	}
	message.Delivery = nil
	if err := writeJSONAtomic(claimed, message); err != nil {
		return err
	}
	if err := os.Rename(claimed, filepath.Join(inbox, "new", messageID+".json")); err != nil {
		return fmt.Errorf("releasing message %s: %w", messageID, err)
	}
	return nil
}

// MarkRead records that the agent saw the message, whether it was delivered or
// still queued (the agent may have read it through another channel). Marking a
// message already read again is a no-op.
func (s Store) MarkRead(sessionID, messageID string) error {
	if err := validName("message id", messageID); err != nil {
		return err
	}
	inbox, err := s.inboxPath(sessionID)
	if err != nil {
		return err
	}
	unlock, err := s.lock(sessionID)
	if err != nil {
		return err
	}
	defer unlock()
	for _, dir := range []string{"cur", "new"} {
		source := filepath.Join(inbox, dir, messageID+".json")
		message, err := readMessage(source)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		now := time.Now()
		message.ReadAt = &now
		if err := writeJSONAtomic(filepath.Join(inbox, "done", messageID+".json"), message); err != nil {
			return err
		}
		if err := os.Remove(source); err != nil {
			return fmt.Errorf("retiring message %s: %w", messageID, err)
		}
		return nil
	}
	if _, err := os.Stat(filepath.Join(inbox, "done", messageID+".json")); err == nil {
		return nil
	}
	return fmt.Errorf("message %s not found in session %s's inbox", messageID, sessionID)
}

// Messages lists every message in the session's inbox, oldest first.
func (s Store) Messages(sessionID string) ([]Message, error) {
	inbox, err := s.inboxPath(sessionID)
	if err != nil {
		return nil, err
	}
	var messages []Message
	for _, dir := range inboxDirs {
		ids, err := messageIDs(filepath.Join(inbox, dir.name))
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			message, err := readMessage(filepath.Join(inbox, dir.name, id+".json"))
			if errors.Is(err, os.ErrNotExist) {
				continue // moved by a concurrent consumer between list and read
			}
			if err != nil {
				return nil, err
			}
			message.State = dir.state
			messages = append(messages, message)
		}
	}
	sort.Slice(messages, func(i, j int) bool { return messages[i].ID < messages[j].ID })
	return messages, nil
}

func (s Store) inboxPath(sessionID string) (string, error) {
	path, err := s.statePath(sessionID)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(path, ".json") + ".inbox", nil
}

func messageIDs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", dir, err)
	}
	var ids []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		ids = append(ids, strings.TrimSuffix(name, ".json"))
	}
	sort.Strings(ids)
	return ids, nil
}

func readMessage(path string) (Message, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Message{}, err
	}
	var message Message
	if err := json.Unmarshal(data, &message); err != nil {
		return Message{}, fmt.Errorf("parsing message %s: %w", path, err)
	}
	return message, nil
}

var (
	idMu     sync.Mutex
	lastNano int64
)

// newMessageID is 16 hex digits of a strictly increasing nanosecond clock and
// 8 random hex digits, so ids sort by creation time and never collide across
// processes.
func newMessageID() string {
	idMu.Lock()
	nano := time.Now().UnixNano()
	if nano <= lastNano {
		nano = lastNano + 1
	}
	lastNano = nano
	idMu.Unlock()
	suffix := make([]byte, 4)
	_, _ = rand.Read(suffix)
	return fmt.Sprintf("%016x%s", nano, hex.EncodeToString(suffix))
}
