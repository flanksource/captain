package control

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/google/uuid"
)

// ErrAnsweredOverSocket is the cause the run's own approval callback is
// cancelled with when the request was answered over the control socket first
// and the callback registered no api.ApprovalRecorder to take the answer.
var ErrAnsweredOverSocket = errors.New("answered over the session control socket")

type pending struct {
	Pending
	// recorder is the callback's own api.ApprovalRecorder, once it offers one.
	recorder func() api.ApprovalRecorder
	answered chan struct{}
	// delivered marks a socket answer the gate returns itself, set with
	// decision before answered is closed.
	delivered bool
	decision  api.ApprovalDecision
}

// Gate lists every request next is asked on the control socket while it is
// open, so another process can answer it. The first answer wins: next's own,
// or one over the socket. A socket answer goes to next's own store when next
// registered an api.ApprovalRecorder (the durable broker does), and next then
// returns it as its own; otherwise next is cancelled with ErrAnsweredOverSocket
// and the gate waits for it to unwind (a terminal form to close) before the
// agent proceeds. A nil next stays nil: a run with no approval callback keeps
// its provider's native behaviour.
func (s *Server) Gate(next api.ApprovalFunc) api.ApprovalFunc {
	if next == nil {
		return nil
	}
	return func(ctx context.Context, req api.ApprovalRequest) (api.ApprovalDecision, error) {
		innerCtx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		innerCtx, recorder := api.WithApprovalRecorderSlot(innerCtx)
		p := s.open(req, recorder)
		type outcome struct {
			decision api.ApprovalDecision
			err      error
		}
		inner := make(chan outcome, 1)
		go func() {
			decision, err := next(innerCtx, req)
			inner <- outcome{decision, err}
		}()
		select {
		case result := <-inner:
			if decision, answered := s.settle(p); answered {
				return decision, nil
			}
			return result.decision, result.err
		case <-p.answered:
			cancel(ErrAnsweredOverSocket)
			<-inner
			return p.decision, nil
		}
	}
}

func (s *Server) open(req api.ApprovalRequest, recorder func() api.ApprovalRecorder) *pending {
	p := &pending{
		Pending:  Pending{ID: uuid.NewString(), Request: req, CreatedAt: time.Now()},
		recorder: recorder,
		answered: make(chan struct{}),
	}
	s.mu.Lock()
	s.pending[p.ID] = p
	s.mu.Unlock()
	return p
}

// settle withdraws p once next has returned, reporting the socket's decision
// instead when the gate took one over the socket first.
func (s *Server) settle(p *pending) (api.ApprovalDecision, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, p.ID)
	return p.decision, p.delivered
}

// answer claims the pending request id for decision. It holds the lock while
// the callback's recorder writes, so the request is answered once: a refused
// write leaves it pending for another try.
func (s *Server) answer(ctx context.Context, id string, decision api.ApprovalDecision) Response {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, open := s.pending[id]
	if !open {
		return refused(CodeNotPending, fmt.Errorf("no pending request %q", id))
	}
	if err := decision.Validate(p.Request); err != nil {
		return refused(CodeInvalid, err)
	}
	if record := p.recorder(); record != nil {
		if err := record(ctx, decision); err != nil {
			return refused(CodeFailed, fmt.Errorf("record the answer to %q: %w", id, err))
		}
		delete(s.pending, id)
		return Response{OK: true}
	}
	delete(s.pending, id)
	p.decision, p.delivered = decision, true
	close(p.answered)
	return Response{OK: true}
}

func (s *Server) list() []Pending {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Pending, 0, len(s.pending))
	for _, p := range s.pending {
		out = append(out, p.Pending)
	}
	slices.SortFunc(out, func(a, b Pending) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return out
}
