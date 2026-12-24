// The channel between a relocated run and its caller over the run's process: messages go out on
// its stdout as JSON, and the caller's replies come back on its stdin, matched to calls by ID.
package remoterun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"

	"github.com/flanksource/captain/pkg/ai/agent/verify"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/commons/logger"
)

// Stdio is the environment's side of the channel: it sends messages on out, the process's
// stdout, and reads the caller's replies from in, its stdin.
func Stdio(out io.Writer, in io.Reader) Serve {
	encoder := json.NewEncoder(out)
	return serveWith(func(message Message) error { return encoder.Encode(message) }, in)
}

// serveWith is the environment's side of a channel that sends messages with write, one at a time,
// and reads the caller's replies from in, its stdin.
func serveWith(write func(Message) error, in io.Reader) Serve {
	s := &stdio{write: write, pending: map[string]chan Reply{}}
	go s.read(json.NewDecoder(in))
	return Serve{Send: s.send, Call: s.call}
}

type stdio struct {
	sending sync.Mutex
	write   func(Message) error

	mu      sync.Mutex
	pending map[string]chan Reply
	calls   int
	stopped error
}

func (s *stdio) send(message Message) error {
	s.sending.Lock()
	defer s.sending.Unlock()
	return s.write(message)
}

// call sends message as a call and waits for its reply.
func (s *stdio) call(message Message) (Reply, error) {
	s.mu.Lock()
	if s.stopped != nil {
		defer s.mu.Unlock()
		return Reply{}, s.stopped
	}
	s.calls++
	message.ID = "call-" + strconv.Itoa(s.calls)
	reply := make(chan Reply, 1)
	s.pending[message.ID] = reply
	s.mu.Unlock()
	if err := s.send(message); err != nil {
		s.mu.Lock()
		delete(s.pending, message.ID)
		s.mu.Unlock()
		return Reply{}, err
	}
	answer, ok := <-reply
	if !ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		return Reply{}, s.stopped
	}
	return answer, nil
}

// read hands each reply to its call until in ends, then fails the calls still waiting.
func (s *stdio) read(in *json.Decoder) {
	for {
		var reply Reply
		if err := in.Decode(&reply); err != nil {
			s.mu.Lock()
			s.stopped = fmt.Errorf("the caller stopped answering: %w", err)
			for id, waiting := range s.pending {
				close(waiting)
				delete(s.pending, id)
			}
			s.mu.Unlock()
			return
		}
		s.mu.Lock()
		waiting, ok := s.pending[reply.ID]
		delete(s.pending, reply.ID)
		s.mu.Unlock()
		if ok {
			waiting <- reply
		}
	}
}

// ErrNoResult is Relay's error when the run's output ends before its result: the run's process
// exited, or was ended, without finishing the run.
var ErrNoResult = errors.New("the relocated run ended without a result")

// Relay is the caller's side of the channel. It reads the run's messages from out, its process's
// stdout; calls started with the spec the run starts with; hands events and verification progress
// to in's OnEvent and Verify.Progress, and the transcript files listed as they change and with the
// result to transcripts, when set; answers tool calls,
// approvals and host calls with in's tools, OnApproval and HostCalls on input, its stdin; and
// returns the run's result and error. Handlers get ctx, with the ID of the call they answer
// (promptrun.CallID). Each message is numbered from the run's start and told to in's OnRelaying
// before it is handled. A run taken over sends its messages again from its start: the first
// in.Seen are replayed, and their calls are answered one at a time, in the order the run made
// them, while every later call is answered as it comes. A message of a kind it doesn't know is
// skipped, and a call of one refused. Relay returns when the run sends its result, out ends, or
// started fails, so a caller cancels a run by ending its process.
func Relay(ctx context.Context, in promptrun.Input, started func(api.Spec) error, transcripts func(TranscriptFiles), out io.Reader, input io.Writer) (promptrun.Result, error) {
	messages := json.NewDecoder(out)
	replies := &replier{out: json.NewEncoder(input)}
	var calls sync.WaitGroup
	var spec *api.Spec
	defer calls.Wait()
	for n := 1; ; n++ {
		var message Message
		if err := messages.Decode(&message); err != nil {
			if errors.Is(err, io.EOF) {
				return promptrun.Result{}, ErrNoResult
			}
			return promptrun.Result{}, fmt.Errorf("read the relocated run's messages: %w", err)
		}
		replayed := n <= in.Seen
		if in.OnRelaying != nil {
			in.OnRelaying(n, replayed)
		}
		switch message.Kind {
		case KindStarted:
			spec = message.Spec
			if spec == nil {
				return promptrun.Result{}, errors.New("relocated run started without a spec")
			}
			if err := started(*spec); err != nil {
				return promptrun.Result{}, fmt.Errorf("the relocated run started, but its start couldn't be recorded: %w", err)
			}
		case KindEvent:
			if in.OnEvent != nil {
				event := message.DecodedEvent()
				if event.Kind == api.EventTurnStart {
					if spec == nil {
						return promptrun.Result{}, errors.New("relocated run sent turn_start before its start spec")
					}
					event.Raw = &api.TurnStart{
						Iteration: message.Iteration, MaxIterations: verify.MaxIterationsForWorkflow(spec.Workflow), Request: *spec,
					}
				}
				in.OnEvent(message.Iteration, event)
			}
		case KindProgress:
			if in.Verify.Progress != nil && message.Progress != nil {
				in.Verify.Progress(*message.Progress)
			}
		case KindTranscripts:
			if transcripts != nil && message.Transcripts != nil {
				transcripts(*message.Transcripts)
			}
		case KindTool, KindApproval, KindHost:
			if replayed {
				// What a replayed call's handler records may build on the calls before it.
				replies.send(answer(ctx, in, message))
				continue
			}
			calls.Add(1)
			go func() {
				defer calls.Done()
				replies.send(answer(ctx, in, message))
			}()
		case KindResult:
			if transcripts != nil && message.Transcripts != nil {
				transcripts(*message.Transcripts)
			}
			result := message.Result.Unwrap()
			if message.Error != "" {
				return result, errors.New(message.Error)
			}
			return result, nil
		default:
			// A run's program may be newer than its caller, as when a caller of an older release
			// takes over a run: what the caller doesn't know is skipped, and a call of it is
			// answered with an error rather than left waiting.
			logger.Warnf("skipped a message of kind %q from the relocated run, which this caller doesn't know", message.Kind)
			if message.ID != "" {
				replies.send(Reply{ID: message.ID, Error: fmt.Sprintf("the caller doesn't know calls of kind %q", message.Kind)})
			}
		}
	}
}

// answer is the caller's reply to call: its tool's output, or its approval decision.
func answer(ctx context.Context, in promptrun.Input, call Message) Reply {
	ctx = promptrun.WithCallID(ctx, call.ID)
	reply := Reply{ID: call.ID}
	if call.Kind == KindHost {
		handle, ok := in.HostCalls[call.Name]
		if !ok {
			reply.Error = fmt.Sprintf("the caller has no host call %q", call.Name)
			return reply
		}
		output, err := handle(ctx, call.Data)
		if err != nil {
			reply.Error = err.Error()
			return reply
		}
		reply.Output = output
		return reply
	}
	if call.Kind == KindApproval {
		if in.Config.OnApproval == nil || call.Approval == nil {
			reply.Error = "the caller asks no approvals"
			return reply
		}
		decision, err := in.Config.OnApproval(ctx, *call.Approval)
		if err != nil {
			reply.Error = err.Error()
			return reply
		}
		reply.Decision = &decision
		return reply
	}
	i := slices.IndexFunc(in.Config.Tools, func(tool api.ToolDefinition) bool { return tool.Name == call.Tool && tool.Handler != nil })
	if i < 0 {
		reply.Error = fmt.Sprintf("the caller has no tool %q", call.Tool)
		return reply
	}
	output, err := in.Config.Tools[i].Handler(ctx, call.Input)
	if err != nil {
		reply.Error = err.Error()
		return reply
	}
	if reply.Output, err = json.Marshal(output); err != nil {
		reply.Error = fmt.Sprintf("encode the output of tool %s: %v", call.Tool, err)
	}
	return reply
}

// replier writes replies one at a time. A reply the run can't read is dropped: the run has ended,
// and Relay sees its output end.
type replier struct {
	mu  sync.Mutex
	out *json.Encoder
}

func (r *replier) send(reply Reply) {
	r.mu.Lock()
	defer r.mu.Unlock()
	_ = r.out.Encode(reply)
}
