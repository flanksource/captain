// Tests the channel between a relocated run and its caller over the run's stdout and stdin: the
// caller sees each message as it is sent, answers calls by ID, and gets the run's result.
package remoterun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/flanksource/commons/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// channel connects an environment's Stdio to a caller's Relay, as a process's stdout and stdin do.
type channel struct {
	stdoutR *io.PipeReader
	stdoutW *io.PipeWriter
	stdinR  *io.PipeReader
	stdinW  *io.PipeWriter
}

func newChannel(t *testing.T) *channel {
	c := &channel{}
	c.stdoutR, c.stdoutW = io.Pipe()
	c.stdinR, c.stdinW = io.Pipe()
	t.Cleanup(func() {
		_ = c.stdoutW.Close()
		_ = c.stdinW.Close()
	})
	return c
}

// environment runs fn as the run in the environment, then ends its stdout, as the process exits.
func (c *channel) environment(fn func(Serve)) {
	go func() {
		fn(Stdio(c.stdoutW, c.stdinR))
		_ = c.stdoutW.Close()
	}()
}

func (c *channel) relay(t *testing.T, in promptrun.Input) (promptrun.Result, error) {
	return c.relayStarted(t, in, func(api.Spec) error { return nil })
}

func (c *channel) relayStarted(t *testing.T, in promptrun.Input, started func(api.Spec) error) (promptrun.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return Relay(ctx, in, started, nil, c.stdoutR, c.stdinW)
}

func TestRelayRebuildsTurnStartFromTheRemoteSpec(t *testing.T) {
	c := newChannel(t)
	spec := api.Spec{Prompt: api.Prompt{User: "check the build"}}
	c.environment(func(serve Serve) {
		_ = serve.Send(StartedMessage(spec))
		_ = serve.Send(EventMessage(0, api.Event{Kind: api.EventTurnStart, Model: "example"}))
		_ = serve.Send(ResultMessage(promptrun.Result{}, nil))
	})
	var got api.Event
	_, err := c.relay(t, promptrun.Input{OnEvent: func(_ int, event api.Event) { got = event }})
	require.NoError(t, err)
	assert.Equal(t, api.Event{Kind: api.EventTurnStart, Model: "example", Raw: &api.TurnStart{Request: spec, MaxIterations: 1}}, got)
}

func TestTheCallerSeesTheRunAndAnswersItsCalls(t *testing.T) {
	c := newChannel(t)
	var events []api.Event
	var progress []api.VerifyReport
	in := promptrun.Input{OnEvent: func(iteration int, event api.Event) {
		assert.Equal(t, 1, iteration)
		events = append(events, event)
	}}
	in.Verify.Progress = func(report api.VerifyReport) { progress = append(progress, report) }
	in.Config.Tools = []api.ToolDefinition{{Name: "todo_search", Handler: func(_ context.Context, input map[string]any) (any, error) {
		return map[string]any{"found": input["query"]}, nil
	}}}
	in.Config.OnApproval = func(_ context.Context, request api.ApprovalRequest) (api.ApprovalDecision, error) {
		return api.ApprovalDecision{Allow: request.Tool == "Bash"}, nil
	}
	var tool, approval Reply
	var toolErr, approvalErr error
	c.environment(func(serve Serve) {
		_ = serve.Send(StartedMessage(api.Spec{Prompt: api.Prompt{User: "fix the build"}}))
		_ = serve.Send(EventMessage(1, api.Event{Kind: api.EventText, Text: "looking"}))
		_ = serve.Send(ProgressMessage(api.VerifyReport{Iteration: 1}))
		tool, toolErr = serve.Call(ToolCallMessage("todo_search", map[string]any{"query": "bug"}))
		approval, approvalErr = serve.Call(ApprovalMessage(api.ApprovalRequest{Tool: "Bash"}))
		_ = serve.Send(ResultMessage(promptrun.Result{Response: &api.Response{Text: "done"}, CostUSD: 0.5}, nil))
	})

	var started []api.Spec
	result, err := c.relayStarted(t, in, func(spec api.Spec) error {
		started = append(started, spec)
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []api.Spec{{Prompt: api.Prompt{User: "fix the build"}}}, started)
	assert.Equal(t, "done", result.Response.Text)
	assert.Equal(t, 0.5, result.CostUSD)
	assert.Equal(t, []api.Event{{Kind: api.EventText, Text: "looking"}}, events)
	assert.Equal(t, []api.VerifyReport{{Iteration: 1}}, progress)

	require.NoError(t, toolErr)
	assert.JSONEq(t, `{"found":"bug"}`, string(tool.Output))
	require.NoError(t, approvalErr)
	require.NotNil(t, approval.Decision)
	assert.True(t, approval.Decision.Allow)
}

func TestARunsErrorReachesTheCaller(t *testing.T) {
	c := newChannel(t)
	c.environment(func(serve Serve) {
		_ = serve.Send(ResultMessage(promptrun.Result{CostUSD: 0.1}, errors.New("verification failed")))
	})
	result, err := c.relay(t, promptrun.Input{})
	require.EqualError(t, err, "verification failed")
	assert.Equal(t, 0.1, result.CostUSD, "the result comes with the run's error")
}

func TestARunWhoseStartCannotBeRecordedEndsTheRelay(t *testing.T) {
	c := newChannel(t)
	c.environment(func(serve Serve) {
		_ = serve.Send(StartedMessage(api.Spec{}))
		_ = serve.Send(ResultMessage(promptrun.Result{}, nil))
	})
	_, err := c.relayStarted(t, promptrun.Input{}, func(api.Spec) error { return errBoom })
	require.EqualError(t, err, "the relocated run started, but its start couldn't be recorded: boom")
}

func TestARunThatEndsWithoutAResultIsAnError(t *testing.T) {
	c := newChannel(t)
	c.environment(func(serve Serve) {
		_ = serve.Send(EventMessage(1, api.Event{Kind: api.EventText, Text: "working"}))
	})
	_, err := c.relay(t, promptrun.Input{})
	require.ErrorIs(t, err, ErrNoResult)
	require.EqualError(t, err, "the relocated run ended without a result")
}

func TestTheCallerRefusesACallItCannotAnswer(t *testing.T) {
	c := newChannel(t)
	var tool, approval Reply
	c.environment(func(serve Serve) {
		tool, _ = serve.Call(ToolCallMessage("todo_search", nil))
		approval, _ = serve.Call(ApprovalMessage(api.ApprovalRequest{Tool: "Bash"}))
		_ = serve.Send(ResultMessage(promptrun.Result{}, nil))
	})
	_, err := c.relay(t, promptrun.Input{})
	require.NoError(t, err)
	assert.Equal(t, `the caller has no tool "todo_search"`, tool.Error)
	assert.Equal(t, "the caller asks no approvals", approval.Error)
}

func TestACallFailsWhenTheCallerStopsAnswering(t *testing.T) {
	c := newChannel(t)
	serve := Stdio(io.Discard, c.stdinR)
	require.NoError(t, c.stdinW.Close())
	_, err := serve.Call(ToolCallMessage("todo_search", nil))
	require.EqualError(t, err, "the caller stopped answering: EOF")
}

func TestTheCallerRefusesOutputThatIsNotAMessage(t *testing.T) {
	c := newChannel(t)
	go func() {
		_, _ = io.WriteString(c.stdoutW, "Downloading dependencies...\n")
		_ = c.stdoutW.Close()
	}()
	_, err := c.relay(t, promptrun.Input{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "read the relocated run's messages: ")
}

func TestTheCallerSkipsAMessageOfAKindItDoesNotKnow(t *testing.T) {
	var log strings.Builder
	previous := logger.StandardLogger()
	logger.Use(&log)
	t.Cleanup(func() { logger.SetLogger(previous) })
	c := newChannel(t)
	var call Reply
	c.environment(func(serve Serve) {
		_ = serve.Send(Message{Kind: "checkpoint"})
		call, _ = serve.Call(Message{Kind: "lease"})
		_ = serve.Send(ResultMessage(promptrun.Result{Passed: true}, nil))
	})
	result, err := c.relay(t, promptrun.Input{})
	require.NoError(t, err, "a run from a newer program goes on past what this caller doesn't know")
	assert.True(t, result.Passed)
	assert.Contains(t, log.String(), `skipped a message of kind "checkpoint" from the relocated run, which this caller doesn't know`)
	assert.Equal(t, `the caller doesn't know calls of kind "lease"`, call.Error, "a call of an unknown kind is answered, so the run doesn't wait on it")
}

func TestRepliesCarryTheirCallsID(t *testing.T) {
	message := roundTrip(t, Message{Kind: KindTool, ID: "call-7", Tool: "todo_search"})
	assert.Equal(t, "call-7", message.ID)
	reply := roundTrip(t, Reply{ID: "call-7", Output: json.RawMessage(`1`)})
	assert.Equal(t, "call-7", reply.ID)
}

func TestTheRunsTranscriptFilesReachTheCaller(t *testing.T) {
	modified := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	changed := TranscriptFiles{Home: "/home/agent", Files: []TranscriptFile{{Source: "claude", Name: "-tmp-captain-run-src/session-1.jsonl", Size: 16, Modified: modified}}}
	all := TranscriptFiles{Home: "/home/agent", Files: []TranscriptFile{
		{Source: "claude", Name: "-tmp-captain-run-src/session-1.jsonl", Size: 32, Modified: modified.Add(time.Second)},
		{Source: "codex", Name: "2026/12/18/rollout-1.jsonl", Size: 8, Modified: modified},
	}}
	c := newChannel(t)
	c.environment(func(serve Serve) {
		_ = serve.Send(TranscriptsMessage(changed))
		result := ResultMessage(promptrun.Result{}, nil)
		result.Transcripts = &all
		_ = serve.Send(result)
	})
	var got []TranscriptFiles
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	_, err := Relay(ctx, promptrun.Input{}, func(api.Spec) error { return nil }, func(files TranscriptFiles) { got = append(got, files) }, c.stdoutR, c.stdinW)
	require.NoError(t, err)
	assert.Equal(t, []TranscriptFiles{changed, all}, got, "the files that changed as they change, and every file with the result")
}

func TestTheCallerAnswersTheHostsCalls(t *testing.T) {
	c := newChannel(t)
	var greeted, unknown Reply
	c.environment(func(serve Serve) {
		greeted, _ = serve.Call(HostCallMessage("greet", json.RawMessage(`{"name":"ada"}`)))
		unknown, _ = serve.Call(HostCallMessage("launch", nil))
		_ = serve.Send(ResultMessage(promptrun.Result{}, nil))
	})
	in := promptrun.Input{HostCalls: map[string]func(context.Context, json.RawMessage) (json.RawMessage, error){
		"greet": func(_ context.Context, data json.RawMessage) (json.RawMessage, error) {
			var who struct{ Name string }
			if err := json.Unmarshal(data, &who); err != nil {
				return nil, err
			}
			return json.Marshal("hello " + who.Name)
		},
	}}
	_, err := c.relay(t, in)
	require.NoError(t, err)
	assert.JSONEq(t, `"hello ada"`, string(greeted.Output))
	assert.Equal(t, `the caller has no host call "launch"`, unknown.Error)
}

// replayedRun writes, as a run taken over would send them from its start: its start, two calls the
// caller that relayed it before had answered, an event, a call made while no caller relayed it,
// and its result.
func replayedRun(t *testing.T, out io.Writer) {
	t.Helper()
	encoder := json.NewEncoder(out)
	call := func(id, query string) Message {
		message := ToolCallMessage("todo_search", map[string]any{"query": query})
		message.ID = id
		return message
	}
	for _, message := range []Message{
		StartedMessage(api.Spec{}),
		call("call-1", "first"),
		call("call-2", "second"),
		EventMessage(1, api.Event{Kind: api.EventText, Text: "looking"}),
		call("call-3", "third"),
		ResultMessage(promptrun.Result{Passed: true}, nil),
	} {
		require.NoError(t, encoder.Encode(message))
	}
}

func TestTheCallsACallerSawBeforeAreAnsweredAgainInTheirOrder(t *testing.T) {
	stdoutR, stdoutW := io.Pipe()
	go func() {
		replayedRun(t, stdoutW)
		_ = stdoutW.Close()
	}()
	var mu sync.Mutex
	var answered []string
	in := promptrun.Input{Seen: 3}
	in.Config.Tools = []api.ToolDefinition{{Name: "todo_search", Handler: func(ctx context.Context, input map[string]any) (any, error) {
		// The first call takes longest: answered at once, the second would overtake it.
		if input["query"] == "first" {
			time.Sleep(200 * time.Millisecond)
		}
		mu.Lock()
		defer mu.Unlock()
		answered = append(answered, promptrun.CallID(ctx)+" "+input["query"].(string))
		return map[string]any{"found": input["query"]}, nil
	}}}
	var numbered []string
	in.OnRelaying = func(n int, replayed bool) { numbered = append(numbered, fmt.Sprintf("%d %t", n, replayed)) }

	_, err := Relay(t.Context(), in, func(api.Spec) error { return nil }, nil, stdoutR, io.Discard)
	require.NoError(t, err)
	assert.Equal(t, []string{"1 true", "2 true", "3 true", "4 false", "5 false", "6 false"}, numbered,
		"each message is numbered from the run's start, those the caller saw before as replayed")
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"call-1 first", "call-2 second", "call-3 third"}, answered,
		"the calls the caller saw before are answered one at a time, in the order the run made them")
}

func TestAHandlerKnowsWhichCallItAnswers(t *testing.T) {
	c := newChannel(t)
	in := promptrun.Input{}
	in.Config.Tools = []api.ToolDefinition{{Name: "todo_search", Handler: func(ctx context.Context, _ map[string]any) (any, error) {
		return promptrun.CallID(ctx), nil
	}}}
	var reply Reply
	c.environment(func(serve Serve) {
		reply, _ = serve.Call(ToolCallMessage("todo_search", nil))
		_ = serve.Send(ResultMessage(promptrun.Result{}, nil))
	})

	_, err := c.relay(t, in)
	require.NoError(t, err)
	var answered string
	require.NoError(t, json.Unmarshal(reply.Output, &answered))
	assert.Equal(t, reply.ID, answered)
	assert.NotEmpty(t, answered)
}
