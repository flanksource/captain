package control

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/state"
	"github.com/google/uuid"
)

// opTimeout bounds one connection: reading its request and running its op.
const opTimeout = 30 * time.Second

// maxSocketPath is the longest path a unix socket address holds on this OS.
var maxSocketPath = len(syscall.RawSockaddrUnix{}.Path) - 1

// Agent is the live session a Server controls.
type Agent interface {
	api.SteerableProvider
	api.InterruptibleProvider
}

// Server serves one agent session's control socket. The zero value is not
// usable; build it with NewServer.
type Server struct {
	agent Agent
	// Dir is the session state directory; empty uses state.DefaultDir.
	Dir string

	mu        sync.Mutex
	pending   map[string]*pending
	sessionID string
	socket    string
	listener  net.Listener
	closed    bool
}

func NewServer(agent Agent) *Server {
	return &Server{agent: agent, pending: map[string]*pending{}}
}

// Socket is the path being served, empty before Bind.
func (s *Server) Socket() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.socket
}

// Bind serves the socket for sessionID and records it in the session's state
// file. Binding the session already served does nothing; a different session
// id (a fork or a new thread) moves the socket to it. A session another live
// host already controls is refused rather than taken over.
func (s *Server) Bind(sessionID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return fmt.Errorf("control: server for session %s is closed", sessionID)
	}
	if sessionID == s.sessionID {
		return nil
	}
	store, err := s.store()
	if err != nil {
		return err
	}
	socket, err := socketPath(store, sessionID)
	if err != nil {
		return err
	}
	self, err := state.CurrentProcess(os.Getpid())
	if err != nil {
		return fmt.Errorf("control: describe this process: %w", err)
	}
	if err := refuseLiveOwner(store, sessionID, self); err != nil {
		return err
	}
	if err := s.unbindLocked(); err != nil {
		return err
	}
	listener, err := listen(store.Dir, socket)
	if err != nil {
		return err
	}
	if _, err := store.Update(sessionID, func(st *state.State) error {
		st.Control = &state.Control{Socket: socket, Process: self}
		return nil
	}); err != nil {
		_ = listener.Close()
		_ = os.Remove(socket)
		return fmt.Errorf("control: record socket for session %s: %w", sessionID, err)
	}
	s.sessionID, s.socket, s.listener = sessionID, socket, listener
	go s.serve(listener)
	return nil
}

// Preflight checks, before a run starts, that its session's socket can be
// served: the state directory resolves and a session id's socket path fits a
// unix socket address. Claude session ids and codex thread ids are both UUIDs,
// so the nil UUID stands in for the id not yet known.
func (s *Server) Preflight() error {
	store, err := s.store()
	if err != nil {
		return err
	}
	_, err = socketPath(store, uuid.Nil.String())
	return err
}

// Close stops serving and removes the socket and its state record.
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return s.unbindLocked()
}

func (s *Server) store() (state.Store, error) {
	if s.Dir != "" {
		return state.Store{Dir: s.Dir}, nil
	}
	dir, err := state.DefaultDir()
	if err != nil {
		return state.Store{}, fmt.Errorf("control: %w", err)
	}
	return state.Store{Dir: dir}, nil
}

func socketPath(store state.Store, sessionID string) (string, error) {
	if _, err := store.Path(sessionID); err != nil {
		return "", fmt.Errorf("control: %w", err)
	}
	socket := filepath.Join(store.Dir, sessionID+".sock")
	if len(socket) <= maxSocketPath {
		return socket, nil
	}
	// Keep the socket in the private state directory. Session IDs cannot
	// start with a dot, so compact names never overlap ordinary ones.
	sum := sha256.Sum256([]byte(sessionID))
	socket = filepath.Join(store.Dir, fmt.Sprintf(".%x.sock", sum[:12]))
	if len(socket) > maxSocketPath {
		return "", fmt.Errorf("control: socket path %s is %d bytes, over the %d a unix socket address holds; shorten XDG_CACHE_HOME", socket, len(socket), maxSocketPath)
	}
	return socket, nil
}

func refuseLiveOwner(store state.Store, sessionID string, self state.Process) error {
	current, err := store.Load(sessionID)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("control: %w", err)
	}
	if current.Control.Live() && current.Control.Process.PID != self.PID {
		return fmt.Errorf("control: session %s is already controlled by process %d at %s", sessionID, current.Control.Process.PID, current.Control.Socket)
	}
	return nil
}

// listen binds socket, replacing a stale socket a dead host left behind.
func listen(dir, socket string) (net.Listener, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("control: create %s: %w", dir, err)
	}
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode().Type() != fs.ModeSocket {
			return nil, fmt.Errorf("control: %s exists and is not a socket", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, fmt.Errorf("control: remove stale socket %s: %w", socket, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("control: stat %s: %w", socket, err)
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, fmt.Errorf("control: listen on %s: %w", socket, err)
	}
	if err := os.Chmod(socket, 0o600); err != nil {
		_ = listener.Close()
		return nil, fmt.Errorf("control: restrict %s: %w", socket, err)
	}
	return listener, nil
}

func (s *Server) unbindLocked() error {
	if s.listener == nil {
		return nil
	}
	sessionID, socket := s.sessionID, s.socket
	errs := []error{s.listener.Close()}
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}
	s.sessionID, s.socket, s.listener = "", "", nil
	store, err := s.store()
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	_, _, err = store.UpdateExisting(sessionID, func(st *state.State) error {
		if st.Control != nil && st.Control.Socket == socket {
			st.Control = nil
		}
		return nil
	})
	errs = append(errs, err)
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("control: unbind session %s: %w", sessionID, err)
	}
	return nil
}

func (s *Server) serve(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		go s.handle(conn)
	}
}

func (s *Server) handle(conn net.Conn) {
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), opTimeout)
	defer cancel()
	_ = conn.SetDeadline(time.Now().Add(opTimeout))
	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := readLine(reader)
	var response Response
	if err != nil {
		response = refused(CodeInvalid, fmt.Errorf("read request: %w", err))
	} else {
		response = s.dispatch(ctx, line)
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		encoded, _ = json.Marshal(refused(CodeFailed, fmt.Errorf("encode response: %w", err)))
	}
	_, _ = conn.Write(append(encoded, '\n'))
}

func (s *Server) dispatch(ctx context.Context, line []byte) Response {
	var req Request
	if err := json.Unmarshal(line, &req); err != nil {
		return refused(CodeInvalid, fmt.Errorf("decode request: %w", err))
	}
	switch req.Op {
	case OpMessage:
		if req.Text == "" {
			return refused(CodeInvalid, errors.New("message has no text"))
		}
		return agentResponse(s.agent.Steer(ctx, api.Spec{Prompt: api.Prompt{User: req.Text}}))
	case OpInterrupt:
		return agentResponse(s.agent.Interrupt(ctx))
	case OpPending:
		return Response{OK: true, Pending: s.list()}
	case OpAnswer:
		if req.Decision == nil {
			return refused(CodeInvalid, fmt.Errorf("answer to %q has no decision", req.ID))
		}
		return s.answer(ctx, req.ID, *req.Decision)
	}
	return refused(CodeInvalid, fmt.Errorf("unknown op %q", req.Op))
}

func agentResponse(err error) Response {
	switch {
	case err == nil:
		return Response{OK: true}
	case errors.Is(err, api.ErrNoActiveTurn):
		return refused(CodeNoActiveTurn, err)
	}
	return refused(CodeFailed, err)
}

func refused(code Code, err error) Response {
	return Response{Code: code, Error: err.Error()}
}

func readLine(reader *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := reader.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, chunk...)
		if len(line) > lineLimit {
			return nil, fmt.Errorf("line exceeds %d bytes", lineLimit)
		}
		if !isPrefix {
			return line, nil
		}
	}
}
