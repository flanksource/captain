package deliver

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/ai/provider/cmux"
	"github.com/flanksource/captain/pkg/session/hook"
	"github.com/flanksource/captain/pkg/session/process"
	"github.com/flanksource/captain/pkg/session/state"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	claudeSessionID = "8c630de6-bdfc-41e6-8dd6-b6d999347dbe"
	codexThreadID   = "01f2a9c0-0000-7000-8000-000000000000"
	messagingToken  = "token-acme"
	threadText      = "Handle playground feedback thread acme-1"
)

var cmuxSurface = &process.Surface{WorkspaceID: "workspace:ws1", SurfaceID: "surface:sf1"}

// recordingCmux is a cmux client whose agent messages are recorded and answer err.
func recordingCmux(calls *[]string, err error) *cmux.Client {
	client := cmux.NewClient("")
	client.Runner = func(_ context.Context, _, _ string, _ time.Duration, args ...string) (string, error) {
		*calls = append(*calls, strings.Join(args, " "))
		return "", err
	}
	return client
}

var _ = Describe("Deliver to a session running captain-hook", func() {
	var (
		store  state.Store
		socket string
		self   state.Process
	)
	ctx := context.Background()
	target := Target{Source: "claude", SessionID: claudeSessionID}

	BeforeEach(func() {
		store = state.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
		socket = filepath.Join(shortTempDir(), "cc.sock")
		var err error
		self, err = state.CurrentProcess(os.Getpid())
		Expect(err).NotTo(HaveOccurred())
	})

	hooked := func(mutate func(*state.State)) {
		_, err := store.Update(claudeSessionID, func(s *state.State) error {
			s.Provider = "claude"
			s.Process = &self
			s.Messaging = &state.Messaging{Socket: socket, Token: messagingToken}
			mutate(s)
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
	}
	inbox := func() []state.Message {
		messages, err := store.Messages(claudeSessionID)
		Expect(err).NotTo(HaveOccurred())
		return messages
	}
	refusedDial := func(context.Context, string) (net.Conn, error) { return nil, os.ErrNotExist }

	It("pushes the framed message over the socket its hooks recorded", func() {
		hooked(func(*state.State) {})
		lines := listenLines(socket)

		result, err := Deliverer{Store: store}.Deliver(ctx, target, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.Channel).To(Equal(ChannelClaudeSocket))
		Expect(result.Status).To(Equal(StatusSent))
		Expect(result.Attempts).To(BeEmpty())
		messages := inbox()
		Expect(messages).To(HaveLen(1))
		Expect(messages[0].ID).To(Equal(result.MessageID))
		Expect(messages[0].Delivery.Channel).To(Equal(ChannelClaudeSocket))
		Expect(<-lines).To(Equal([]map[string]any{
			{"type": "auth", "token": messagingToken},
			{"type": "user", "message": map[string]any{"role": "user", "content": hook.FormatMessages([]state.Message{messages[0]})}},
		}))
	})

	It("leaves the message for an armed waiter when the socket refuses the connection", func() {
		hooked(func(s *state.State) {
			s.Waiter = &state.Waiter{PID: os.Getpid(), ArmedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour)}
		})

		result, err := Deliverer{Store: store, Dial: refusedDial}.Deliver(ctx, target, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.Channel).To(Equal(ChannelWaiter))
		Expect(result.Status).To(Equal(StatusQueued))
		Expect(result.Attempts).To(HaveLen(1))
		Expect(result.Attempts[0].Channel).To(Equal(ChannelClaudeSocket))
		Expect(result.Attempts[0].Error).To(ContainSubstring(socket))
		Expect(inbox()[0].State).To(Equal(state.MessageQueued), "a refused push returns the message to the queue")
	})

	It("hands the message to the recorded cmux pane, saying why each earlier channel was passed over", func() {
		hooked(func(s *state.State) { s.Surface = &state.Surface{SurfaceID: "surface-recorded"} })
		var calls []string

		result, err := Deliverer{Store: store, Dial: refusedDial, Cmux: recordingCmux(&calls, nil)}.Deliver(ctx, target, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.Channel).To(Equal(ChannelCmuxMessage))
		Expect([]Channel{result.Attempts[0].Channel, result.Attempts[1].Channel}).To(Equal([]Channel{ChannelClaudeSocket, ChannelWaiter}))
		messages := inbox()
		Expect(calls).To(Equal([]string{"agent message surface-recorded --from captain -- " + hook.FormatMessages(messages[:1])}),
			"the framed id lets ingest record that the agent read it")
		Expect(messages[0].Delivery.Channel).To(Equal(ChannelCmuxMessage), "the inbox must not deliver a second copy")
	})

	It("leaves the message queued for the next prompt when no channel can push it", func() {
		hooked(func(s *state.State) { s.Messaging = nil })

		result, err := Deliverer{Store: store}.Deliver(ctx, target, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.Channel).To(Equal(ChannelInbox))
		Expect(result.Status).To(Equal(StatusQueued))
		Expect(result.Attempts[0].Error).To(ContainSubstring("CLAUDE_CODE_MESSAGING_SOCKET"))
		Expect(inbox()[0].State).To(Equal(state.MessageQueued))
	})

	It("keeps a partial socket write final, without a second copy elsewhere", func() {
		hooked(func(s *state.State) { s.Surface = &state.Surface{SurfaceID: "surface-recorded"} })
		conn, peer := net.Pipe()
		DeferCleanup(peer.Close)
		var calls []string
		deliverer := Deliverer{Store: store, Cmux: recordingCmux(&calls, nil), Dial: func(context.Context, string) (net.Conn, error) {
			return partialSocketWrite{Conn: conn}, nil
		}}

		_, err := deliverer.Deliver(ctx, target, threadText)

		Expect(err).To(MatchError(io.ErrUnexpectedEOF))
		Expect(calls).To(BeEmpty())
		Expect(inbox()[0].State).To(Equal(state.MessageDelivered), "the agent may have it, so it is not requeued")
	})

	It("reports a message a hook claimed first as delivered by that hook", func() {
		hooked(func(*state.State) {})
		queued, err := store.Enqueue(claudeSessionID, state.Message{From: "captain", Text: threadText})
		Expect(err).NotTo(HaveOccurred())
		_, err = store.ClaimPending(claudeSessionID, state.ChannelHookContext)
		Expect(err).NotTo(HaveOccurred())
		session, err := store.Load(claudeSessionID)
		Expect(err).NotTo(HaveOccurred())
		run := delivery{store: store, target: target, session: &session, hooked: true, message: queued}

		done, err := run.send(ChannelClaudeSocket, StatusSent, func() error {
			Fail("a claimed message must not be pushed again")
			return nil
		}, errSocketUnavailable)

		Expect(err).NotTo(HaveOccurred())
		Expect(done).To(BeTrue())
		Expect(run.result.Channel).To(Equal(state.ChannelHookContext))
		Expect(run.result.Status).To(Equal(StatusDelivered))
	})

	It("refuses a message longer than claude's line limit before connecting", func() {
		hooked(func(*state.State) {})
		_, err := Deliverer{Store: store}.Deliver(ctx, target, strings.Repeat("x", claudeLineLimit))
		Expect(err).To(MatchError(ContainSubstring("line limit")))
	})

	It("ignores the state of an agent process that has exited", func() {
		exited := exec.Command("true")
		Expect(exited.Run()).To(Succeed())
		hooked(func(s *state.State) { s.Process = &state.Process{PID: exited.Process.Pid, StartedAt: time.Now()} })
		var calls []string

		result, err := Deliverer{Store: store, Cmux: recordingCmux(&calls, nil)}.Deliver(ctx,
			Target{Source: "claude", SessionID: claudeSessionID, Surface: cmuxSurface}, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(Result{Channel: ChannelCmuxMessage, Status: StatusQueued}))
		Expect(inbox()).To(BeEmpty())
	})
})

var _ = Describe("Deliver to a session without captain-hook", func() {
	ctx := context.Background()
	var store state.Store

	BeforeEach(func() {
		GinkgoT().Setenv(EnvCodexHome, GinkgoT().TempDir())
		store = state.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
	})

	It("queues the message on the codex thread named by its session id", func() {
		const codexHome = "/codex/profile"
		var home string
		var args []string
		deliverer := Deliverer{Store: store, Codex: func(_ context.Context, envHome string, argv ...string) error {
			home = envHome
			args = argv
			return nil
		}}

		result, err := deliverer.Deliver(ctx, Target{Source: "codex", SessionID: codexThreadID, Environment: map[string]string{EnvCodexHome: codexHome}, Surface: cmuxSurface}, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(Result{Channel: ChannelCodexQueue, Status: StatusQueued,
			Attempts: []Attempt{{Channel: ChannelCodexSteer, Error: "no steerable Codex daemon turn"}}}))
		Expect(home).To(Equal(codexHome))
		Expect(args).To(Equal([]string{"queue", "--thread", codexThreadID, "--message=" + threadText}))
	})

	It("falls back to the cmux pane when the codex queue is unavailable", func() {
		var calls []string
		deliverer := Deliverer{Store: store, Cmux: recordingCmux(&calls, nil), Codex: func(context.Context, string, ...string) error {
			return exec.ErrNotFound
		}}

		result, err := deliverer.Deliver(ctx, Target{Source: "codex", SessionID: codexThreadID, Surface: cmuxSurface}, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result.Channel).To(Equal(ChannelCmuxMessage))
		Expect(result.Attempts).To(HaveLen(2))
		Expect(result.Attempts[0].Channel).To(Equal(ChannelCodexSteer))
		Expect(result.Attempts[1].Channel).To(Equal(ChannelCodexQueue))
	})

	It("hands the message to cmux's agent inbox for the surface instead of typing into its prompt", func() {
		var calls []string

		result, err := Deliverer{Store: store, Cmux: recordingCmux(&calls, nil)}.Deliver(ctx, Target{Source: "claude", SessionID: claudeSessionID, Surface: cmuxSurface}, threadText)

		Expect(err).NotTo(HaveOccurred())
		Expect(result).To(Equal(Result{Channel: ChannelCmuxMessage, Status: StatusQueued}))
		Expect(calls).To(Equal([]string{"agent message " + cmuxSurface.SurfaceID + " --from " + messageSender + " -- " + threadText}))
	})

	DescribeTable("reports no channel only when cmux never started",
		func(cmuxErr error, wantNoChannel bool) {
			client := cmux.NewClient("")
			client.Runner = func(context.Context, string, string, time.Duration, ...string) (string, error) {
				return "", cmuxErr
			}

			_, err := Deliverer{Store: store, Cmux: client}.Deliver(ctx, Target{Source: "claude", SessionID: claudeSessionID, Surface: cmuxSurface}, threadText)

			Expect(err).To(MatchError(ContainSubstring(cmuxSurface.SurfaceID)))
			Expect(errors.Is(err, ErrNoChannel)).To(Equal(wantNoChannel))
		},
		Entry("cmux binary missing", fmt.Errorf("%w: exec: \"cmux\": executable file not found in $PATH", cmux.ErrNotStarted), true),
		Entry("cmux ran and failed", errors.New("cmux agent message failed (exit 1): socket closed"), false),
	)

	It("names the surface when cmux refuses the agent message", func() {
		var calls []string
		refusal := errors.New("cmux agent message failed (exit 1): agent messages are off")

		_, err := Deliverer{Store: store, Cmux: recordingCmux(&calls, refusal)}.Deliver(ctx, Target{Source: "claude", SessionID: claudeSessionID, Surface: cmuxSurface}, threadText)

		Expect(err).To(MatchError(And(ContainSubstring(cmuxSurface.SurfaceID), ContainSubstring("agent messages are off"))))
	})

	It("names what is missing when no channel reaches the session", func() {
		_, err := Deliverer{Store: store}.Deliver(ctx, Target{Source: "claude", SessionID: claudeSessionID}, threadText)
		Expect(err).To(And(MatchError(ErrNoChannel), MatchError(ContainSubstring("no captain-hook state"))))
	})
})

var _ = Describe("Codex queue rejection", func() {
	DescribeTable("permits fallback only when the queue rejected the write",
		func(code int, stderr string, want bool) {
			Expect(codexQueueRejected(code, stderr)).To(Equal(want))
		},
		Entry("CLI without queue support", 2, "error: unrecognized subcommand 'queue'\n\nUsage: codex [COMMAND]", true),
		Entry("daemon without queue support", 1, "Error: the local app-server daemon does not support thread/queue/add; update or restart the local app-server daemon: failed to queue session message", true),
		Entry("thread absent from the app server", 1, "Error: failed to queue session message: thread/queue/add failed: failed to read thread: invalid thread-store request: no rollout found for thread id "+codexThreadID+" (code -32603)", true),
		Entry("server disconnected during send", 1, "Error: failed to queue session message: transport closed", false),
	)
})

type partialSocketWrite struct{ net.Conn }

func (partialSocketWrite) Write([]byte) (int, error) { return 1, io.ErrUnexpectedEOF }

// shortTempDir keeps unix socket paths under the 104-byte sun_path limit that
// a nested GinkgoT().TempDir() on macOS exceeds.
func shortTempDir() string {
	dir, err := os.MkdirTemp("/tmp", "deliver")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(os.RemoveAll, dir)
	return dir
}

// listenLines accepts one connection on socket and reports the JSON lines it
// sent before closing its side.
func listenLines(socket string) <-chan []map[string]any {
	listener, err := net.Listen("unix", socket)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(listener.Close)
	out := make(chan []map[string]any, 1)
	go func() {
		defer GinkgoRecover()
		conn, err := listener.Accept()
		Expect(err).NotTo(HaveOccurred())
		defer conn.Close()
		var lines []map[string]any
		scanner := bufio.NewScanner(conn)
		for scanner.Scan() {
			var line map[string]any
			Expect(json.Unmarshal(scanner.Bytes(), &line)).To(Succeed())
			lines = append(lines, line)
		}
		out <- lines
	}()
	return out
}
