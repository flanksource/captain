package cmux

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/ai/history"
	"github.com/flanksource/captain/pkg/claude"
)

func TestSessionLogPath(t *testing.T) {
	got, err := SessionLogPath("/tmp/work", "abc-123")
	if err != nil {
		t.Fatalf("SessionLogPath() error = %v", err)
	}
	wantSuffix := filepath.Join(claude.NormalizePath("/tmp/work"), "abc-123.jsonl")
	if !strings.HasSuffix(got, wantSuffix) {
		t.Fatalf("SessionLogPath() = %q, want suffix %q", got, wantSuffix)
	}
	if !strings.HasPrefix(got, history.GetProjectsDir()) {
		t.Fatalf("SessionLogPath() = %q, want prefix %q", got, history.GetProjectsDir())
	}
}

func TestSessionLogPathRequiresSessionID(t *testing.T) {
	if _, err := SessionLogPath("/tmp/work", ""); err == nil {
		t.Fatal("expected error for empty session id")
	}
}

func writeSessionLog(t *testing.T, path string, lines ...string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSessionTailerStreamsAndCompletesOnEndTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeSessionLog(t, path,
		`{"type":"assistant","sessionId":"s","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","message":{"content":[{"type":"tool_result"}]}}`,
		`{"type":"assistant","sessionId":"s","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"done"}]}}`,
	)

	tailer := sessionTailer{path: path, pollInterval: time.Millisecond, appearTimeout: 200 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var kinds []history.SessionEventKind
	completed, err := tailer.tail(ctx, func(ev history.SessionEvent) { kinds = append(kinds, ev.Kind) })
	if err != nil {
		t.Fatalf("tail() error = %v", err)
	}
	if !completed {
		t.Fatal("tail() completed = false, want true")
	}
	wantKinds := []history.SessionEventKind{history.EventToolUse, history.EventAssistantText, history.EventTurnEnd}
	if len(kinds) != len(wantKinds) {
		t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
	}
	for i := range wantKinds {
		if kinds[i] != wantKinds[i] {
			t.Fatalf("kinds = %v, want %v", kinds, wantKinds)
		}
	}
}

func TestSessionTailerTerminatesOnAPIError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	// A synthetic API error (stop_sequence) is terminal: the tailer must stop and
	// emit an EventError rather than waiting for quiescence or a turn end.
	writeSessionLog(t, path,
		`{"type":"assistant","sessionId":"s","message":{"model":"<synthetic>","stop_reason":"stop_sequence","content":[{"type":"text","text":"API Error: 529 Overloaded"}]},"error":"server_error","isApiErrorMessage":true,"apiErrorStatus":529}`,
	)

	tailer := sessionTailer{path: path, pollInterval: time.Millisecond, appearTimeout: 200 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var kinds []history.SessionEventKind
	completed, err := tailer.tail(ctx, func(ev history.SessionEvent) { kinds = append(kinds, ev.Kind) })
	if err != nil {
		t.Fatalf("tail() error = %v", err)
	}
	if !completed {
		t.Fatal("tail() completed = false, want true (an error is terminal)")
	}
	if len(kinds) != 1 || kinds[0] != history.EventError {
		t.Fatalf("kinds = %v, want [error]", kinds)
	}
}

func TestSessionTailerPausesOnAskUserQuestion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeSessionLog(t, path,
		`{"type":"assistant","sessionId":"s","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"ask-1","name":"AskUserQuestion","input":{"questions":[{"question":"Which database?"}]}}]}}`,
	)

	tailer := sessionTailer{path: path, pollInterval: time.Millisecond, appearTimeout: 200 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var events []history.SessionEvent
	completed, err := tailer.tail(ctx, func(ev history.SessionEvent) { events = append(events, ev) })
	if err != nil || !completed {
		t.Fatalf("tail() = (%v, %v), want paused terminal outcome", completed, err)
	}
	if len(events) != 1 || !isUserQuestionEvent(events[0]) || events[0].ToolUse.ToolUseID != "ask-1" {
		t.Fatalf("events = %+v, want AskUserQuestion ask-1", events)
	}
}

func TestSessionTailerPlanModeIgnoresEndTurnUntilExitPlanMode(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeSessionLog(t, path,
		`{"type":"assistant","sessionId":"s","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"intermediate"}]}}`,
		`{"type":"assistant","sessionId":"s","message":{"stop_reason":"tool_use","content":[{"type":"tool_use","id":"plan-1","name":"ExitPlanMode","input":{"plan":"1. Inspect\n2. Implement","planFilePath":"/repo/.claude/plans/example.md"}}]}}`,
	)

	tailer := sessionTailer{
		path:          path,
		pollInterval:  time.Millisecond,
		appearTimeout: 200 * time.Millisecond,
		terminal:      planModeTerminalEvent,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var events []history.SessionEvent
	completed, err := tailer.tail(ctx, func(ev history.SessionEvent) { events = append(events, ev) })

	if err != nil || !completed {
		t.Fatalf("tail() = (%v, %v), want terminal plan outcome", completed, err)
	}
	if len(events) != 3 {
		t.Fatalf("events = %+v, want intermediate text + end turn + ExitPlanMode", events)
	}
	last := events[len(events)-1]
	if last.Kind != history.EventToolUse || last.ToolUse.Tool != "ExitPlanMode" {
		t.Fatalf("last event = %+v, want ExitPlanMode", last)
	}
}

func TestSessionTailerPlanModeUsesTimeoutInsteadOfQuiescence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	writeSessionLog(t, path,
		`{"type":"assistant","sessionId":"s","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"waiting for background agents"}]}}`,
	)

	tailer := sessionTailer{
		path:          path,
		pollInterval:  time.Millisecond,
		appearTimeout: 200 * time.Millisecond,
		quiescePeriod: 5 * time.Millisecond,
		terminal:      planModeTerminalEvent,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	completed, err := tailer.tail(ctx, func(history.SessionEvent) {})

	if completed {
		t.Fatal("plan-mode tail completed on quiescence before ExitPlanMode")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("tail() error = %v, want context deadline", err)
	}
}

func TestSessionTailerCompletesOnQuiescence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	// No end_turn — only a mid-turn entry; completion must come from quiescence.
	writeSessionLog(t, path,
		`{"type":"assistant","message":{"stop_reason":"tool_use","content":[{"type":"text","text":"working"}]}}`,
	)

	tailer := sessionTailer{path: path, pollInterval: time.Millisecond, appearTimeout: 200 * time.Millisecond, quiescePeriod: 20 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	completed, err := tailer.tail(ctx, func(history.SessionEvent) {})
	if err != nil || !completed {
		t.Fatalf("tail() = (%v, %v), want (true, nil)", completed, err)
	}
}

func TestSessionTailerSeekToEndSkipsStaleTurn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	// A resumed session's log already ends in the prior turn's end_turn. seekToEnd
	// must skip it so the resume run isn't reported complete before it starts.
	writeSessionLog(t, path,
		`{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"old"}]}}`,
	)

	tailer := sessionTailer{path: path, pollInterval: time.Millisecond, appearTimeout: 200 * time.Millisecond, seekToEnd: true}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	var got []history.SessionEventKind
	completed, err := tailer.tail(ctx, func(ev history.SessionEvent) { got = append(got, ev.Kind) })
	if completed {
		t.Fatal("seekToEnd tailer completed on a stale end_turn")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("tail() error = %v, want context deadline", err)
	}
	if len(got) != 0 {
		t.Fatalf("seekToEnd should skip pre-existing events, got %v", got)
	}
}

func TestSessionTailerReturnsNotFound(t *testing.T) {
	tailer := sessionTailer{path: filepath.Join(t.TempDir(), "missing.jsonl"), pollInterval: time.Millisecond, appearTimeout: 5 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := tailer.tail(ctx, func(history.SessionEvent) {}); !errors.Is(err, errSessionLogNotFound) {
		t.Fatalf("tail() error = %v, want errSessionLogNotFound", err)
	}
}

func TestSessionTailerWaitsForAppearance(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	go func() {
		time.Sleep(20 * time.Millisecond)
		writeSessionLog(t, path,
			`{"type":"assistant","message":{"stop_reason":"end_turn","content":[{"type":"text","text":"hi"}]}}`,
		)
	}()

	tailer := sessionTailer{path: path, pollInterval: time.Millisecond, appearTimeout: 500 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	completed, err := tailer.tail(ctx, func(history.SessionEvent) {})
	if err != nil || !completed {
		t.Fatalf("tail() = (%v, %v), want (true, nil)", completed, err)
	}
}
