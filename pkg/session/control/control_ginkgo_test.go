package control_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/control"
	"github.com/flanksource/captain/pkg/session/state"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

const (
	sessionID   = "8c630de6-bdfc-41e6-8dd6-b6d999347dbe"
	steeredText = "also update the acme changelog"
)

// fakeAgent records what was steered into it and answers with err.
type fakeAgent struct {
	mu          sync.Mutex
	steered     []string
	interrupted int
	err         error
}

func (a *fakeAgent) Steer(_ context.Context, req api.Spec) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err == nil {
		a.steered = append(a.steered, req.Prompt.User)
	}
	return a.err
}

func (a *fakeAgent) Interrupt(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.err == nil {
		a.interrupted++
	}
	return a.err
}

// shortDir is a state directory short enough for a unix socket address; the
// test runner's own temp dir on macOS is not.
func shortDir() string {
	dir, err := os.MkdirTemp("/tmp", "ctl")
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(os.RemoveAll, dir)
	return filepath.Join(dir, "session")
}

var commandApproval = api.ApprovalRequest{
	Tool: "Bash", Kind: api.ApprovalKindCommand, ToolUseID: "toolu_acme", Interruptible: true,
	Command: &api.CommandApproval{Command: "make release"},
}

var _ = Describe("Session control socket", func() {
	var (
		ctx    context.Context
		agent  *fakeAgent
		server *control.Server
		store  state.Store
	)

	BeforeEach(func() {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 10*time.Second)
		DeferCleanup(cancel)
		agent = &fakeAgent{}
		store = state.Store{Dir: shortDir()}
		server = control.NewServer(agent)
		server.Dir = store.Dir
		DeferCleanup(server.Close)
	})

	discover := func() control.Client {
		client, err := control.Discover(store, sessionID)
		Expect(err).NotTo(HaveOccurred())
		return client
	}

	Describe("binding", func() {
		It("records a 0600 socket served by this process in the session's state file", func() {
			Expect(server.Bind(sessionID)).To(Succeed())

			saved, err := store.Load(sessionID)
			Expect(err).NotTo(HaveOccurred())
			Expect(saved.Control.Socket).To(Equal(filepath.Join(store.Dir, sessionID+".sock")))
			Expect(saved.Control.Process.PID).To(Equal(os.Getpid()))
			Expect(saved.Control.Live()).To(BeTrue())
			info, err := os.Stat(saved.Control.Socket)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(os.FileMode(0o600)))
		})

		It("keeps the state the hook recorded and removes only its own section on close", func() {
			_, err := store.Update(sessionID, func(s *state.State) error {
				s.Provider = "claude"
				s.Messaging = &state.Messaging{Socket: "/tmp/claude.sock", Token: "token-acme"}
				return nil
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(server.Bind(sessionID)).To(Succeed())
			socket := server.Socket()

			Expect(server.Close()).To(Succeed())

			saved, err := store.Load(sessionID)
			Expect(err).NotTo(HaveOccurred())
			Expect(saved.Control).To(BeNil())
			Expect(saved.Messaging).To(Equal(&state.Messaging{Socket: "/tmp/claude.sock", Token: "token-acme"}))
			Expect(socket).NotTo(BeAnExistingFile())
		})

		It("replaces a socket file a dead host left behind", func() {
			Expect(os.MkdirAll(store.Dir, 0o700)).To(Succeed())
			stale := control.NewServer(agent)
			stale.Dir = store.Dir
			Expect(stale.Bind(sessionID)).To(Succeed())
			// Simulate a crash: the listener goes, the socket file and record stay.
			_, err := store.Update(sessionID, func(s *state.State) error {
				s.Control.Process = state.Process{PID: 1 << 30, StartedAt: time.Unix(1, 0)}
				return nil
			})
			Expect(err).NotTo(HaveOccurred())

			Expect(server.Bind(sessionID)).To(Succeed())
			Expect(discover().Message(ctx, steeredText)).To(Succeed())
		})

		It("moves the socket when the session id changes", func() {
			const forkedID = "01f2a9c0-0000-7000-8000-000000000000"
			Expect(server.Bind(sessionID)).To(Succeed())
			Expect(server.Bind(forkedID)).To(Succeed())

			original, err := store.Load(sessionID)
			Expect(err).NotTo(HaveOccurred())
			Expect(original.Control).To(BeNil())
			_, err = control.Discover(store, forkedID)
			Expect(err).NotTo(HaveOccurred())
		})

		It("serves a UUID session when the full socket path would be 112 bytes", func() {
			const cacheLen = 112 - len("/captain/session/"+sessionID+".sock")
			root := filepath.Dir(store.Dir)
			GinkgoT().Setenv("XDG_CACHE_HOME", filepath.Join(root, strings.Repeat("x", cacheLen-len(root)-1)))
			server.Dir = ""
			dir, err := state.DefaultDir()
			Expect(err).NotTo(HaveOccurred())
			store.Dir = dir

			Expect(server.Preflight()).To(Succeed())
			Expect(server.Bind(sessionID)).To(Succeed())
			client := discover()
			Expect(filepath.Dir(client.Socket)).To(Equal(dir))
			Expect(len(client.Socket)).To(BeNumerically("<=", 103))
			Expect(client.Message(ctx, steeredText)).To(Succeed())
			Expect(agent.steered).To(Equal([]string{steeredText}))

			Expect(server.Close()).To(Succeed())
			Expect(client.Socket).NotTo(BeAnExistingFile())
		})

		It("refuses a socket path too long for a unix socket address", func() {
			server.Dir = filepath.Join(store.Dir, fmt.Sprintf("%0120d", 0))
			Expect(server.Bind(sessionID)).To(MatchError(ContainSubstring("shorten XDG_CACHE_HOME")))
		})

		It("refuses, before a run starts, a state directory too long for any session's socket", func() {
			Expect(server.Preflight()).To(Succeed())
			server.Dir = filepath.Join(store.Dir, fmt.Sprintf("%0120d", 0))
			Expect(server.Preflight()).To(MatchError(ContainSubstring("shorten XDG_CACHE_HOME")))
		})

		It("reports a session with no live socket as unavailable", func() {
			_, err := control.Discover(store, sessionID)
			Expect(err).To(MatchError(control.ErrUnavailable))
		})
	})

	Describe("messages", func() {
		BeforeEach(func() { Expect(server.Bind(sessionID)).To(Succeed()) })

		It("steers the text into the running turn", func() {
			Expect(discover().Message(ctx, steeredText)).To(Succeed())
			Expect(agent.steered).To(Equal([]string{steeredText}))
		})

		It("reports a session between turns as having no active turn", func() {
			agent.err = fmt.Errorf("claude-agent: %w to steer", api.ErrNoActiveTurn)
			err := discover().Message(ctx, steeredText)
			Expect(errors.Is(err, api.ErrNoActiveTurn)).To(BeTrue(), "got %v", err)
		})

		It("interrupts the running turn", func() {
			Expect(discover().Interrupt(ctx)).To(Succeed())
			Expect(agent.interrupted).To(Equal(1))
		})
	})

	Describe("approvals", func() {
		BeforeEach(func() { Expect(server.Bind(sessionID)).To(Succeed()) })

		// blockingBroker stands in for the run's own broker (a terminal form, a
		// durable row): it answers only when its context ends, with that cause.
		blockingBroker := func(causes chan<- error) api.ApprovalFunc {
			return func(ctx context.Context, _ api.ApprovalRequest) (api.ApprovalDecision, error) {
				<-ctx.Done()
				causes <- context.Cause(ctx)
				return api.ApprovalDecision{}, ctx.Err()
			}
		}

		ask := func(gate api.ApprovalFunc, req api.ApprovalRequest) (<-chan api.ApprovalDecision, <-chan error) {
			decisions, errs := make(chan api.ApprovalDecision, 1), make(chan error, 1)
			go func() {
				decision, err := gate(ctx, req)
				decisions <- decision
				errs <- err
			}()
			return decisions, errs
		}

		pendingOne := func(client control.Client) control.Pending {
			var pending []control.Pending
			Eventually(func() ([]control.Pending, error) {
				var err error
				pending, err = client.Pending(ctx)
				return pending, err
			}).Should(HaveLen(1))
			return pending[0]
		}

		It("lists a request and resolves it with the answer given over the socket", func() {
			causes := make(chan error, 1)
			decisions, errs := ask(server.Gate(blockingBroker(causes)), commandApproval)
			client := discover()

			pending := pendingOne(client)
			Expect(pending.Request).To(Equal(commandApproval))
			Expect(client.Answer(ctx, pending.ID, api.ApprovalDecision{Message: "not on a friday", Interrupt: true})).To(Succeed())

			Eventually(decisions).Should(Receive(Equal(api.ApprovalDecision{Message: "not on a friday", Interrupt: true})))
			Expect(<-errs).NotTo(HaveOccurred())
			Expect(<-causes).To(MatchError(control.ErrAnsweredOverSocket), "the run's own broker is withdrawn")
			Expect(client.Pending(ctx)).To(BeEmpty())
		})

		It("answers a question with the answers keyed by question index", func() {
			question := api.ApprovalRequest{
				Tool: "AskUserQuestion", Kind: api.ApprovalKindQuestion,
				Questions: []api.TerminalQuestion{{ID: "env", Text: "Which environment?", Options: []string{"staging", "acme-prod"}}},
			}
			decisions, _ := ask(server.Gate(blockingBroker(make(chan error, 1))), question)
			client := discover()
			answer := api.ApprovalDecision{Allow: true, UpdatedInput: map[string]any{"answers": map[string]any{"1": "staging"}}}

			Expect(client.Answer(ctx, pendingOne(client).ID, answer)).To(Succeed())

			Eventually(decisions).Should(Receive(Equal(answer)))
		})

		It("refuses an answer that does not fit the request and keeps it pending", func() {
			decisions, _ := ask(server.Gate(blockingBroker(make(chan error, 1))), commandApproval)
			client := discover()
			pending := pendingOne(client)

			err := client.Answer(ctx, pending.ID, api.ApprovalDecision{Allow: true, Scope: api.ApprovalScopeSession})

			var refused *control.Error
			Expect(errors.As(err, &refused)).To(BeTrue(), "got %v", err)
			Expect(refused.Code).To(Equal(control.CodeInvalid))
			Expect(client.Pending(ctx)).To(HaveLen(1))
			Consistently(decisions, 100*time.Millisecond).ShouldNot(Receive())
		})

		It("withdraws the request when the run's own broker answers first", func() {
			gate := server.Gate(func(context.Context, api.ApprovalRequest) (api.ApprovalDecision, error) {
				return api.ApprovalDecision{Allow: true}, nil
			})

			Expect(gate(ctx, commandApproval)).To(Equal(api.ApprovalDecision{Allow: true}))

			client := discover()
			Expect(client.Pending(ctx)).To(BeEmpty())
			err := client.Answer(ctx, "missing-acme", api.ApprovalDecision{Allow: true})
			var refused *control.Error
			Expect(errors.As(err, &refused)).To(BeTrue(), "got %v", err)
			Expect(refused.Code).To(Equal(control.CodeNotPending))
		})

		Describe("a callback that records answers in its own store", func() {
			// storeBroker stands in for the durable broker: it registers a
			// recorder for its row and returns whatever the row is resolved to.
			type storeBroker struct {
				recorded  chan api.ApprovalDecision
				refuse    error
				cancelled chan error
			}
			callback := func(b *storeBroker) api.ApprovalFunc {
				return func(ctx context.Context, _ api.ApprovalRequest) (api.ApprovalDecision, error) {
					api.RegisterApprovalRecorder(ctx, func(_ context.Context, decision api.ApprovalDecision) error {
						if b.refuse != nil {
							return b.refuse
						}
						b.recorded <- decision
						return nil
					})
					select {
					case decision := <-b.recorded:
						return decision, nil
					case <-ctx.Done():
						b.cancelled <- context.Cause(ctx)
						return api.ApprovalDecision{}, ctx.Err()
					}
				}
			}
			newBroker := func() *storeBroker {
				return &storeBroker{recorded: make(chan api.ApprovalDecision, 1), cancelled: make(chan error, 1)}
			}

			It("writes the answer to the callback's store and returns it from there, without cancelling it", func() {
				broker := newBroker()
				decisions, errs := ask(server.Gate(callback(broker)), commandApproval)
				client := discover()
				denial := api.ApprovalDecision{Message: "not on a friday"}

				Expect(client.Answer(ctx, pendingOne(client).ID, denial)).To(Succeed())

				Eventually(decisions).Should(Receive(Equal(denial)))
				Expect(<-errs).NotTo(HaveOccurred())
				Expect(broker.cancelled).NotTo(Receive())
				Expect(client.Pending(ctx)).To(BeEmpty())
			})

			It("keeps the request pending when the store refuses the answer", func() {
				broker := newBroker()
				broker.refuse = errors.New("approval acme-1 is already resolved")
				decisions, _ := ask(server.Gate(callback(broker)), commandApproval)
				client := discover()
				pending := pendingOne(client)

				err := client.Answer(ctx, pending.ID, api.ApprovalDecision{Allow: true})

				var refused *control.Error
				Expect(errors.As(err, &refused)).To(BeTrue(), "got %v", err)
				Expect(refused.Code).To(Equal(control.CodeFailed))
				Expect(refused.Message).To(ContainSubstring("already resolved"))
				Expect(client.Pending(ctx)).To(HaveLen(1))
				Consistently(decisions, 100*time.Millisecond).ShouldNot(Receive())
			})
		})

		It("leaves a run with no approval callback without one", func() {
			Expect(server.Gate(nil)).To(BeNil())
		})
	})
})
