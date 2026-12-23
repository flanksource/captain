package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/flanksource/captain/pkg/ai"
	"net/http"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/task"
)

// runSubBuffer bounds each SSE subscriber's channel. A subscriber that can't
// keep up is dropped (and reconnects to replay) rather than stalling the run.
const runSubBuffer = 64

// runStream is the in-process pub/sub buffer for one prompt run's session.Message
// frames. Every frame is buffered for replay to late/reconnecting subscribers
// and fanned out to current subscribers.
// VerifyFrame, setVerify and cloneVerify live in prompt_run_stream_verify.go.

type runStream struct {
	mu            sync.Mutex
	entries       []session.Message
	subs          map[chan session.Message]struct{}
	eventSubs     map[chan runStreamEvent]struct{}
	run           PromptRunFrame
	chatState     *ChatStateFrame
	verify        *VerifyFrame
	cancel        context.CancelFunc
	stopRequested bool
	done          bool
	summary       *PromptRunSummary
	errMsg        string
	endedAt       time.Time
	observer      func(int, ai.Event)
	onComplete    func(PromptRunSummary)
	// onReplace learns the render that replaced a resume that failed.
	onReplace     func(PromptRenderResult)
	finished      chan struct{}
	conversation  *promptConversation
	previous      *runStream
	resumeSession string
	// session is the summary of the session the run drives; see
	// prompt_run_stream_summary.go.
	session runSessionSummary
	// trackGit, workspace and git are the run's tree; see prompt_run_git.go.
	trackGit  bool
	workspace *RunWorkspaceFrame
	git       *runGit
	// asksApprovals and approvals are the tools waiting on the page; see
	// prompt_run_approvals.go.
	asksApprovals bool
	approvals     []RunApproval
}

func newRunStream() *runStream {
	return &runStream{
		finished:  make(chan struct{}),
		subs:      map[chan session.Message]struct{}{},
		eventSubs: map[chan runStreamEvent]struct{}{},
	}
}

type runStreamEvent struct {
	name string
	data any
}

// publish appends a frame and fans it out. A subscriber whose buffer is full is
// dropped (it can reconnect and replay) rather than blocking the producer.
func (s *runStream) publish(e session.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.done {
		return
	}
	s.entries = append(s.entries, e)
	s.summarizeEntryLocked(e)
	for ch := range s.subs {
		select {
		case ch <- e:
		default:
			delete(s.subs, ch)
			close(ch)
		}
	}
	s.publishEventLocked(runStreamEvent{name: "entry", data: e})
}

func (s *runStream) setRun(frame PromptRunFrame) {
	s.mu.Lock()
	s.run = frame
	s.publishEventLocked(runStreamEvent{name: "run", data: frame})
	s.mu.Unlock()
}

func (s *runStream) setChatState(frame ChatStateFrame) {
	s.mu.Lock()
	copy := frame
	copy.Queued = append([]ChatQueuedMessage(nil), frame.Queued...)
	copy.DiscardedMessageIDs = append([]string(nil), frame.DiscardedMessageIDs...)
	s.chatState = &copy
	s.run.SessionID = frame.SessionID
	s.run.Capabilities = frame.Capabilities
	s.publishEventLocked(runStreamEvent{name: "state", data: copy})
	s.mu.Unlock()
}

func (s *runStream) setCancel(cancel context.CancelFunc) {
	s.mu.Lock()
	s.cancel = cancel
	requested := s.stopRequested
	s.mu.Unlock()
	if requested {
		cancel()
	}
}

func (s *runStream) requestStop() bool {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return false
	}
	s.stopRequested = true
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return true
}

func (s *runStream) wasStopped() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopRequested
}

func (s *runStream) publishEventLocked(event runStreamEvent) {
	for ch := range s.eventSubs {
		select {
		case ch <- event:
		default:
			delete(s.eventSubs, ch)
			close(ch)
		}
	}
}

// complete marks the run finished successfully and closes all subscribers.
func (s *runStream) complete(sum PromptRunSummary) { s.finish(&sum, "") }

// fail marks the run finished with an error and closes all subscribers.
func (s *runStream) fail(msg string) PromptRunSummary {
	summary := PromptRunSummary{Error: msg}
	s.finish(&summary, msg)
	return summary
}

func (s *runStream) finish(sum *PromptRunSummary, errMsg string) {
	s.mu.Lock()
	if s.done {
		s.mu.Unlock()
		return
	}
	s.done = true
	s.errMsg = errMsg
	s.endedAt = time.Now()
	if errMsg != "" {
		s.run.Status = "error"
	} else {
		s.run.Status = "done"
	}
	if sum != nil {
		if sum.RunID == "" {
			sum.RunID = s.run.RunID
		}
		if sum.SessionID == "" {
			sum.SessionID = s.run.SessionID
		}
		if sum.Model == "" {
			sum.Model = s.run.Model
		}
		if sum.Mode == "" {
			sum.Mode = s.run.Mode
			sum.Provider = s.run.Provider
		}
		if sum.SessionID != "" {
			s.run.SessionID = sum.SessionID
		}
	}
	s.summary = sum
	if sum != nil && sum.Success && s.resumeSession == "" {
		s.resumeSession = sum.SessionID
	}
	close(s.finished)
	for ch := range s.subs {
		delete(s.subs, ch)
		close(ch)
	}
	for ch := range s.eventSubs {
		delete(s.eventSubs, ch)
		close(ch)
	}
	callback := s.onComplete
	s.mu.Unlock()
	if callback != nil && sum != nil {
		callback(*sum)
	}
}

// setRunMetadata records the run's session id and model, and republishes the
// run frame when the session id changes so a live follower learns which
// session to subscribe to without waiting for the terminal summary.
func (s *runStream) setRunMetadata(sessionID, model string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	changed := sessionID != "" && sessionID != s.run.SessionID
	if sessionID != "" {
		s.run.SessionID = sessionID
	}
	if model != "" {
		s.run.Model = model
	}
	s.updateSessionLocked(func(*task.SessionSummary) {})
	if changed && !s.done {
		s.publishEventLocked(runStreamEvent{name: "run", data: s.run})
	}
}

// subscribe atomically snapshots the replay buffer and registers a live channel
// under one lock, so no frame is missed between replay and live delivery. When
// the run already finished, ch is nil and the terminal state is returned.
func (s *runStream) subscribe() (replay []session.Message, ch chan session.Message, done bool, summary *PromptRunSummary, errMsg string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	replay = append([]session.Message(nil), s.entries...)
	if s.done {
		return replay, nil, true, s.summary, s.errMsg
	}
	ch = make(chan session.Message, runSubBuffer)
	s.subs[ch] = struct{}{}
	return replay, ch, false, nil, ""
}

func (s *runStream) subscribeEvents() (promptRunSnapshotBody, chan runStreamEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot := promptRunSnapshotBody{
		Run:       s.run,
		Entries:   append([]session.Message(nil), s.entries...),
		State:     cloneChatState(s.chatState),
		Verify:    cloneVerify(s.verify),
		Workspace: s.workspace,
		Approvals: s.approvals,
	}
	if s.done {
		snapshot.Done, snapshot.Summary, snapshot.Error = true, s.summary, s.errMsg
		return snapshot, nil
	}
	ch := make(chan runStreamEvent, runSubBuffer)
	s.eventSubs[ch] = struct{}{}
	return snapshot, ch
}

func (s *runStream) unsubscribeEvents(ch chan runStreamEvent) {
	if ch == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.eventSubs[ch]; ok {
		delete(s.eventSubs, ch)
		close(ch)
	}
}

func (s *runStream) state() (bool, *PromptRunSummary, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done, s.summary, s.errMsg
}

func (s *runStream) snapshot() ([]session.Message, bool, *PromptRunSummary, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]session.Message(nil), s.entries...), s.done, s.summary, s.errMsg
}

func (s *runStream) terminalAt() (bool, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done, s.endedAt
}

// runBroker owns the live runStreams keyed by run id.
type runBroker struct {
	mu   sync.Mutex
	runs map[string]*runStream
	// trackGit has each run snapshot its tree at start. Runs are then kept until
	// the process exits: their page still reads them.
	trackGit bool
	// approvals has each run ask its page before a tool that needs approval.
	approvals bool
}

var promptRuns = &runBroker{runs: map[string]*runStream{}}

func (b *runBroker) create(runID string) *runStream {
	stopPromptRunsOnShutdown()
	b.mu.Lock()
	defer b.mu.Unlock()
	s := newRunStream()
	s.trackGit, s.asksApprovals = b.trackGit, b.approvals
	b.runs[runID] = s
	return s
}

func (b *runBroker) get(runID string) (*runStream, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s, ok := b.runs[runID]
	return s, ok
}

// AwaitPromptRun blocks until the run reaches the terminal frame its SSE stream
// ends with and returns that summary. A run that ended in an error frame returns
// its summary together with that error. ctx cancellation returns ctx.Err() and
// leaves the run going.
func AwaitPromptRun(ctx context.Context, runID string) (PromptRunSummary, error) {
	stream, ok := promptRuns.get(runID)
	if !ok {
		return PromptRunSummary{}, fmt.Errorf("unknown prompt run %q", runID)
	}
	for {
		snapshot, ch := stream.subscribeEvents()
		if snapshot.Done {
			return terminalSummary(runID, snapshot.Summary, snapshot.Error)
		}
		// The channel closes at the terminal frame, or when the subscriber fell
		// behind and was dropped; either way the next snapshot says which.
		if err := drainRunEvents(ctx, stream, ch); err != nil {
			return PromptRunSummary{}, err
		}
	}
}

var (
	ErrUnknownPromptRun  = errors.New("unknown prompt run")
	ErrPromptRunTerminal = errors.New("prompt run is terminal")
)

// StopPromptRun stops a launched run, as POST /{runId}/stop does: a chat run
// through its chat, any other through its stream. The run then ends with a
// "stopped" terminal frame.
func StopPromptRun(runID string) error {
	stream, ok := promptRuns.get(runID)
	if !ok {
		return fmt.Errorf("%w %q", ErrUnknownPromptRun, runID)
	}
	stopped := false
	if chat, found := promptChats.getRun(runID); found {
		stopped = chat.stop()
	} else {
		stopped = stream.requestStop()
	}
	if !stopped {
		return fmt.Errorf("%w: %q", ErrPromptRunTerminal, runID)
	}
	return nil
}

func drainRunEvents(ctx context.Context, stream *runStream, ch chan runStreamEvent) error {
	for {
		select {
		case <-ctx.Done():
			stream.unsubscribeEvents(ch)
			return ctx.Err()
		case _, open := <-ch:
			if !open {
				return nil
			}
		}
	}
}

func terminalSummary(runID string, summary *PromptRunSummary, errMsg string) (PromptRunSummary, error) {
	if summary == nil {
		return PromptRunSummary{}, fmt.Errorf("prompt run %q finished without a summary (error %q)", runID, errMsg)
	}
	if errMsg != "" {
		return *summary, fmt.Errorf("prompt run %q failed: %s", runID, errMsg)
	}
	return *summary, nil
}

// prunePromptRuns periodically evicts finished runs older than the retention
// window (aligned with clicky's ~10min task GC) until ctx is cancelled.
func prunePromptRuns(ctx context.Context, b *runBroker) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.prune(15 * time.Minute)
			promptSessionQueue.prune()
		}
	}
}

// prune drops finished runs whose end time is older than maxAge. Live runs are
// always retained.
func (b *runBroker) prune(maxAge time.Duration) {
	cutoff := time.Now().Add(-maxAge)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.trackGit {
		return
	}
	for id, s := range b.runs {
		if done, end := s.terminalAt(); done && !end.IsZero() && end.Before(cutoff) {
			delete(b.runs, id)
		}
	}
}

// promptRunSnapshotBody is everything a subscriber needs to render the run as
// it stands at the moment it connects, before a single live event arrives. It
// is both what subscribeEvents hands a new SSE subscriber and the JSON body of
// the snapshot endpoint, so the two can never describe different runs.
type promptRunSnapshotBody struct {
	Run       PromptRunFrame     `json:"run"`
	Entries   []session.Message  `json:"entries"`
	State     *ChatStateFrame    `json:"state,omitempty"`
	Verify    *VerifyFrame       `json:"verify,omitempty"`
	Workspace *RunWorkspaceFrame `json:"workspace,omitempty"`
	Approvals []RunApproval      `json:"approvals,omitempty"`
	Done      bool               `json:"done"`
	Summary   *PromptRunSummary  `json:"summary,omitempty"`
	Error     string             `json:"error,omitempty"`
}

// handlePromptRunStream streams a run's session.Message frames as SSE:
//
//	event: entry  data: <session.Message>   (one per frame; replayed on connect)
//	event: verify data: <VerifyFrame>        (latest verification state; sent on connect)
//	event: workspace data: <RunWorkspaceFrame> (where the run works, when git is tracked)
//	event: approvals data: []<RunApproval>    (every tool waiting for an answer, on each change)
//	event: done   data: <PromptRunSummary>   (terminal, success)
//	event: error  data: <PromptRunSummary>   (terminal, failure)
func handlePromptRunStream(b *runBroker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream, ok := b.get(r.PathValue("runId"))
		if !ok {
			http.Error(w, "unknown run", http.StatusNotFound)
			return
		}
		flusher, ok := w.(http.Flusher)
		if !ok {
			http.Error(w, "streaming unsupported", http.StatusInternalServerError)
			return
		}
		setSSEHeaders(w)

		snapshot, ch := stream.subscribeEvents()
		defer stream.unsubscribeEvents(ch)
		writeSSE(w, "run", snapshot.Run)
		for _, e := range snapshot.Entries {
			writeSSE(w, "entry", e)
		}
		if snapshot.State != nil {
			writeSSE(w, "state", snapshot.State)
		}
		if snapshot.Verify != nil {
			writeSSE(w, "verify", snapshot.Verify)
		}
		if snapshot.Workspace != nil {
			writeSSE(w, "workspace", snapshot.Workspace)
		}
		if len(snapshot.Approvals) > 0 {
			writeSSE(w, "approvals", snapshot.Approvals)
		}
		if snapshot.Done {
			writeTerminal(w, snapshot.Summary, snapshot.Error)
			flusher.Flush()
			return
		}
		flusher.Flush()

		heartbeat := time.NewTicker(15 * time.Second)
		defer heartbeat.Stop()
		for {
			select {
			case <-r.Context().Done():
				return
			case event, open := <-ch:
				if !open {
					if d, sum, em := stream.state(); d {
						writeTerminal(w, sum, em)
						flusher.Flush()
					}
					return
				}
				writeSSE(w, event.name, event.data)
				flusher.Flush()
			case <-heartbeat.C:
				fmt.Fprint(w, ": ping\n\n")
				flusher.Flush()
			}
		}
	}
}

// handlePromptRunSnapshot returns the full buffered state for initial load or
// reconnect fallback.
func handlePromptRunSnapshot(b *runBroker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		stream, ok := b.get(r.PathValue("runId"))
		if !ok {
			http.Error(w, "unknown run", http.StatusNotFound)
			return
		}
		snapshot, ch := stream.subscribeEvents()
		stream.unsubscribeEvents(ch)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snapshot)
	}
}

func cloneChatState(state *ChatStateFrame) *ChatStateFrame {
	if state == nil {
		return nil
	}
	copy := *state
	copy.Queued = append([]ChatQueuedMessage(nil), state.Queued...)
	copy.DiscardedMessageIDs = append([]string(nil), state.DiscardedMessageIDs...)
	return &copy
}

func setSSEHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
}

func writeSSE(w http.ResponseWriter, event string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		log.Warnf("prompt run stream: dropping %q frame: marshal failed: %v", event, err)
		return
	}
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
}

func writeTerminal(w http.ResponseWriter, summary *PromptRunSummary, errMsg string) {
	switch {
	case errMsg != "":
		if summary != nil {
			writeSSE(w, "error", summary)
		} else {
			writeSSE(w, "error", map[string]string{"error": errMsg})
		}
	case summary != nil:
		writeSSE(w, "done", summary)
	default:
		writeSSE(w, "done", map[string]string{"status": "completed"})
	}
}

// remove drops a run's stream from the broker. Synchronous CLI runs that
// borrow the stream machinery deregister on completion — nothing will ever
// subscribe, and prune() only runs under `captain serve`.
func (b *runBroker) remove(runID string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.runs, runID)
}
