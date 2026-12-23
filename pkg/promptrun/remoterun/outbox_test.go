// Tests the outbox: the environment writes the run's messages to numbered segments and notes each on
// stdout, and the caller reads the segments the notices name, so a run's messages never pass
// through the process's output.
package remoterun

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// readLocal reads the caller's view of a segment from this machine, as the environment's
// ReadFile would: a missing one is fs.ErrNotExist.
func readLocal(_ context.Context, path string) (io.ReadCloser, error) {
	return os.Open(path)
}

// segments are the outbox's sealed segments, by name, with what each holds.
func segments(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	held := map[string]string{}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		require.NoError(t, err)
		held[entry.Name()] = string(data)
	}
	return held
}

// noticeLines are the segment notices an outbox writes on the run's stdout, read as they come.
type noticeLines struct {
	w     *io.PipeWriter
	lines *bufio.Scanner
}

func newNotices(t *testing.T) noticeLines {
	r, w := io.Pipe()
	t.Cleanup(func() { _ = r.Close() })
	return noticeLines{w: w, lines: bufio.NewScanner(r)}
}

// next waits for the next notice: its segment is sealed by then.
func (n noticeLines) next(t *testing.T) string {
	t.Helper()
	require.True(t, n.lines.Scan(), "a notice comes: %v", n.lines.Err())
	return n.lines.Text()
}

// kinds are the kinds of the messages in a segment, in order.
func kinds(t *testing.T, segment string) []string {
	t.Helper()
	var kinds []string
	decoder := json.NewDecoder(strings.NewReader(segment))
	for decoder.More() {
		var message Message
		require.NoError(t, decoder.Decode(&message))
		kinds = append(kinds, message.Kind)
	}
	return kinds
}

// withSegments sets how long events wait and how big a segment grows before it is sealed, for one
// test.
func withSegments(t *testing.T, delay time.Duration, size int) {
	previousDelay, previousSize := segmentDelay, segmentSize
	segmentDelay, segmentSize = delay, size
	t.Cleanup(func() { segmentDelay, segmentSize = previousDelay, previousSize })
}

func TestAnOutboxSealsACallWithTheEventsBeforeItAtOnce(t *testing.T) {
	withSegments(t, time.Hour, 1<<20)
	dir := filepath.Join(t.TempDir(), "outbox")
	notices := newNotices(t)
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	serve, err := Outbox(dir, notices.w, stdinR)
	require.NoError(t, err)

	require.NoError(t, serve.Send(EventMessage(1, api.Event{Kind: api.EventText, Text: "looking"})))
	assert.Empty(t, segments(t, dir), "an event waits for more")

	replied := make(chan error, 1)
	go func() {
		_, err := serve.Call(ToolCallMessage("todo_search", nil))
		replied <- err
	}()
	assert.Equal(t, `{"kind":"segment","seq":1}`, notices.next(t))
	assert.Equal(t, []string{KindEvent, KindTool}, kinds(t, segments(t, dir)["1.jsonl"]))

	_, err = fmt.Fprintln(stdinW, `{"id":"call-1"}`)
	require.NoError(t, err)
	require.NoError(t, <-replied, "the call's reply still comes on stdin")
}

func TestAnOutboxSealsTheStartAndTheResultAtOnce(t *testing.T) {
	withSegments(t, time.Hour, 1<<20)
	dir := filepath.Join(t.TempDir(), "outbox")
	var notices bytes.Buffer
	serve, err := Outbox(dir, &notices, strings.NewReader(""))
	require.NoError(t, err)

	require.NoError(t, serve.Send(StartedMessage(api.Spec{})))
	require.NoError(t, serve.Send(ResultMessage(promptrun.Result{}, nil)))

	held := segments(t, dir)
	assert.Equal(t, []string{KindStarted}, kinds(t, held["1.jsonl"]))
	assert.Equal(t, []string{KindResult}, kinds(t, held["2.jsonl"]))
	assert.Len(t, held, 2, "nothing half-written is left beside the segments")
	assert.Equal(t, `{"kind":"segment","seq":1}`+"\n"+`{"kind":"segment","seq":2}`+"\n", notices.String())
}

func TestAnOutboxSealsEventsOnceTheyHaveWaited(t *testing.T) {
	withSegments(t, 50*time.Millisecond, 1<<20)
	dir := filepath.Join(t.TempDir(), "outbox")
	notices := newNotices(t)
	serve, err := Outbox(dir, notices.w, strings.NewReader(""))
	require.NoError(t, err)

	require.NoError(t, serve.Send(EventMessage(1, api.Event{Kind: api.EventText, Text: "one"})))
	require.NoError(t, serve.Send(ProgressMessage(api.VerifyReport{Iteration: 1})))
	assert.Equal(t, `{"kind":"segment","seq":1}`, notices.next(t))
	assert.Equal(t, []string{KindEvent, KindProgress}, kinds(t, segments(t, dir)["1.jsonl"]))
}

func TestAnOutboxSealsAFullSegmentAndGivesABigMessageOneOfItsOwn(t *testing.T) {
	// An event encodes to some 400 bytes before its text.
	withSegments(t, time.Hour, 1000)
	dir := filepath.Join(t.TempDir(), "outbox")
	serve, err := Outbox(dir, io.Discard, strings.NewReader(""))
	require.NoError(t, err)

	small := EventMessage(1, api.Event{Kind: api.EventText, Text: "small"})
	big := EventMessage(1, api.Event{Kind: api.EventToolResult, Text: strings.Repeat("x", 2000)})
	require.NoError(t, serve.Send(small))
	require.NoError(t, serve.Send(big))
	require.NoError(t, serve.Send(small))

	held := segments(t, dir)
	require.Len(t, held, 2, "the small event before the big one is sealed apart from it, and the one after waits")
	assert.Equal(t, []string{KindEvent}, kinds(t, held["1.jsonl"]))
	assert.Contains(t, held["2.jsonl"], strings.Repeat("x", 2000))
	assert.Equal(t, []string{KindEvent}, kinds(t, held["2.jsonl"]))
}

func TestAnOutboxThatCannotSealSaysWhyAndSealsWhatWaitedWithTheNextMessage(t *testing.T) {
	withSegments(t, time.Hour, 1<<20)
	dir := filepath.Join(t.TempDir(), "outbox")
	var notices bytes.Buffer
	// The caller answers nothing, but its stdin stays open for the run's call.
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	serve, err := Outbox(dir, &notices, stdinR)
	require.NoError(t, err)
	require.NoError(t, serve.Send(EventMessage(1, api.Event{})))
	require.NoError(t, os.Remove(dir))

	_, err = serve.Call(ToolCallMessage("todo_search", nil))
	require.ErrorContains(t, err, "seal segment 1 of the run's outbox")
	assert.Empty(t, notices.String())

	require.NoError(t, os.Mkdir(dir, 0o700))
	require.NoError(t, serve.Send(ResultMessage(promptrun.Result{}, nil)))
	assert.Equal(t, []string{KindEvent, KindResult}, kinds(t, segments(t, dir)["1.jsonl"]),
		"what waited isn't lost, and the call the run was told failed never reaches the caller")
	assert.Equal(t, `{"kind":"segment","seq":1}`+"\n", notices.String())
}

func TestAnOutboxThatCannotBeMadeSaysWhy(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	_, err := Outbox(filepath.Join(file, "outbox"), io.Discard, strings.NewReader(""))
	require.ErrorContains(t, err, "make the run's outbox")
}

// readMessages reads every message the caller's reader gives, and the error it ends with.
func readMessages(t *testing.T, out string, dir string, limit int64) ([]string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	messages := Messages(ctx, strings.NewReader(out), dir, readLocal, limit)
	defer messages.Close()
	var kinds []string
	decoder := json.NewDecoder(messages)
	for {
		var message Message
		if err := decoder.Decode(&message); err != nil {
			if err == io.EOF {
				return kinds, nil
			}
			return kinds, err
		}
		kinds = append(kinds, message.Kind)
	}
}

func writeSegment(t *testing.T, dir string, seq int, messages ...Message) {
	t.Helper()
	var data bytes.Buffer
	for _, message := range messages {
		require.NoError(t, json.NewEncoder(&data).Encode(message))
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.jsonl", seq)), data.Bytes(), 0o600))
}

func TestTheCallerReadsTheSegmentsTheNoticesNameInOrder(t *testing.T) {
	dir := t.TempDir()
	writeSegment(t, dir, 1, StartedMessage(api.Spec{}))
	writeSegment(t, dir, 2, EventMessage(1, api.Event{}), ToolCallMessage("todo_search", nil))
	writeSegment(t, dir, 3, ResultMessage(promptrun.Result{}, nil))

	// Segment 1's notice never came: the run ended between sealing it and noting it.
	got, err := readMessages(t, `{"kind":"segment","seq":2}`+"\n"+`{"kind":"segment","seq":3}`+"\n", dir, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, []string{KindStarted, KindEvent, KindTool, KindResult}, got)
}

func TestTheCallerPassesOnAMessageTheRunSentOnItsOutput(t *testing.T) {
	dir := t.TempDir()
	writeSegment(t, dir, 1, StartedMessage(api.Spec{}))
	// A run that can't make its outbox sends why on its output.
	got, err := readMessages(t, `{"kind":"segment","seq":1}`+"\n"+`{"kind":"result","error":"no outbox"}`+"\n", dir, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, []string{KindStarted, KindResult}, got)
}

func TestTheCallerReadsOnPastTheLastNoticeOnceTheOutputEnds(t *testing.T) {
	dir := t.TempDir()
	writeSegment(t, dir, 1, StartedMessage(api.Spec{}))
	writeSegment(t, dir, 2, ResultMessage(promptrun.Result{}, nil))

	got, err := readMessages(t, `{"kind":"segment","seq":1}`+"\n", dir, 1<<20)
	require.NoError(t, err)
	assert.Equal(t, []string{KindStarted, KindResult}, got, "the result whose notice was lost is read")
}

func TestASegmentNotedButMissingEndsTheMessages(t *testing.T) {
	dir := t.TempDir()
	writeSegment(t, dir, 1, StartedMessage(api.Spec{}))

	got, err := readMessages(t, `{"kind":"segment","seq":2}`+"\n", dir, 1<<20)
	require.EqualError(t, err, "segment 2 of the run's outbox is missing, though the run noted segment 2")
	assert.Equal(t, []string{KindStarted}, got)
}

func TestASegmentOverTheLimitEndsTheMessages(t *testing.T) {
	dir := t.TempDir()
	writeSegment(t, dir, 1, EventMessage(1, api.Event{Text: strings.Repeat("x", 200)}))

	_, err := readMessages(t, `{"kind":"segment","seq":1}`+"\n", dir, 100)
	require.EqualError(t, err, "segment 1 of the run's outbox is more than the 100 bytes a segment may be")
}

func TestASegmentThatCannotBeReadEndsTheMessages(t *testing.T) {
	read := func(context.Context, string) (io.ReadCloser, error) { return nil, fs.ErrPermission }
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	messages := Messages(ctx, strings.NewReader(`{"kind":"segment","seq":1}`+"\n"), "/outbox", read, 1<<20)
	defer messages.Close()
	_, err := io.ReadAll(messages)
	require.EqualError(t, err, "read segment 1 of the run's outbox: permission denied")
}

func TestARunRelayedThroughItsOutboxReachesTheCaller(t *testing.T) {
	withSegments(t, 20*time.Millisecond, 1<<20)
	dir := filepath.Join(t.TempDir(), "outbox")
	stdoutR, stdoutW := io.Pipe()
	stdinR, stdinW := io.Pipe()
	defer stdinW.Close()
	go func() {
		serve, err := Outbox(dir, stdoutW, stdinR)
		if err != nil {
			_ = stdoutW.CloseWithError(err)
			return
		}
		_ = serve.Send(StartedMessage(api.Spec{}))
		_ = serve.Send(EventMessage(1, api.Event{Kind: api.EventToolResult, Text: strings.Repeat("y", 3<<20)}))
		reply, err := serve.Call(ToolCallMessage("todo_search", map[string]any{"query": "bug"}))
		if err != nil {
			_ = stdoutW.CloseWithError(err)
			return
		}
		_ = serve.Send(ResultMessage(promptrun.Result{Response: &api.Response{Text: string(reply.Output)}}, nil))
		_ = stdoutW.Close()
	}()

	var events []api.Event
	in := promptrun.Input{OnEvent: func(_ int, event api.Event) { events = append(events, event) }}
	in.Config.Tools = []api.ToolDefinition{{Name: "todo_search", Handler: func(_ context.Context, input map[string]any) (any, error) {
		return input["query"], nil
	}}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	messages := Messages(ctx, stdoutR, dir, readLocal, 64<<20)
	defer messages.Close()
	result, err := Relay(ctx, in, func(api.Spec) error { return nil }, nil, messages, stdinW)
	require.NoError(t, err)
	assert.Equal(t, `"bug"`, result.Response.Text)
	require.Len(t, events, 1)
	assert.Len(t, events[0].Text, 3<<20, "a message bigger than any output buffer arrives whole")
}
