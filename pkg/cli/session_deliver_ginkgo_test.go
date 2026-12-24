package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	muxclient "github.com/flanksource/captain/pkg/ai/provider/cmux"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/cmux"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/captain/pkg/session/deliver"
	"github.com/flanksource/captain/pkg/session/hook"
	sessionstate "github.com/flanksource/captain/pkg/session/state"
	clickyprocess "github.com/flanksource/clicky/process"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = DescribeTable("live delivery permits a requested model or permission mode only when the live process runs it",
	func(recordedModel string, recordedMode api.PermissionMode, message liveMessage, conflict string) {
		item := SessionGetItem{
			CaptainID: "session-acme", Summary: SessionRecord{Model: recordedModel},
			Detail: &session.Session{PermissionMode: recordedMode},
		}

		err := liveMessageMatches(item, message)

		if conflict == "" {
			Expect(err).NotTo(HaveOccurred())
			return
		}
		Expect(chatErrorStatus(err)).To(Equal(http.StatusConflict))
		Expect(err).To(MatchError(ContainSubstring(conflict)))
	},
	Entry("nothing requested keeps the current model and posture", "claude-opus-5-5", api.PermissionAuto, liveMessage{}, ""),
	Entry("the recorded model and posture", "claude-opus-5-5", api.PermissionAuto,
		liveMessage{Model: "claude-opus-5-5", PermissionMode: api.PermissionAuto}, ""),
	Entry("another model", "claude-opus-5-5", api.PermissionAuto, liveMessage{Model: "claude-sonnet-5"}, `model "claude-opus-5-5"`),
	Entry("any model when none is recorded", "", api.PermissionAuto, liveMessage{Model: "claude-sonnet-5"}, "an unrecorded model"),
	Entry("another posture", "claude-opus-5-5", api.PermissionAuto, liveMessage{PermissionMode: api.PermissionPlan}, `permission mode "auto"`),
	Entry("any posture when none is recorded", "claude-opus-5-5", api.PermissionMode(""),
		liveMessage{PermissionMode: api.PermissionDefault}, "an unrecorded permission mode"),
)

var _ = DescribeTable("a codex delivery target is accepted only while the discovered process still runs",
	func(ctx SpecContext, current *clickyprocess.Process, conflict string) {
		const codexPID = 9_900_700
		discovered := time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)
		previousRead, previousSnapshot := readProcessEnvironment, discoverProcesses
		DeferCleanup(func() { readProcessEnvironment, discoverProcesses = previousRead, previousSnapshot })
		// The environment of a PID reused by a process that is not codex
		// declares no thread, so only the start time can tell them apart.
		readProcessEnvironment = func(context.Context, int, clickyprocess.EnvironmentOptions) (map[string]string, error) {
			return map[string]string{}, nil
		}
		discoverProcesses = func(context.Context, clickyprocess.SnapshotOptions) (*clickyprocess.Snapshot, error) {
			if current == nil {
				return clickyprocess.NewSnapshot(nil), nil
			}
			process := *current
			process.PID = codexPID
			if process.StartedAt == nil {
				process.StartedAt = &discovered
			}
			return clickyprocess.NewSnapshot([]clickyprocess.Process{process}), nil
		}
		item := SessionGetItem{CaptainID: "session-acme", ProviderSessionID: "thread-acme"}

		target, err := processDeliveryTarget(ctx, item, agentProcess{PID: codexPID, Source: "codex", StartedAt: &discovered})

		if conflict == "" {
			Expect(err).NotTo(HaveOccurred())
			Expect(target.SessionID).To(Equal("thread-acme"))
			return
		}
		Expect(chatErrorStatus(err)).To(Equal(http.StatusConflict))
		Expect(err).To(MatchError(ContainSubstring(conflict)))
	},
	Entry("the same process", &clickyprocess.Process{Status: "sleeping"}, ""),
	Entry("a later process that reused the PID",
		&clickyprocess.Process{Status: "sleeping", StartedAt: ptrTime(time.Date(2026, 11, 29, 9, 5, 0, 0, time.UTC))},
		"no longer running"),
	Entry("a process that exited", nil, "no longer running"),
)

func ptrTime(at time.Time) *time.Time { return &at }

var _ = Describe("SessionHandler deliver", Ordered, func() {
	// Above every OS's pid limit: the sampled process record for sessions
	// without captain-hook state.
	const (
		livePID  = 9_900_680
		codexPID = livePID + 2
	)
	var (
		db       *database.DB
		live     *database.Session
		ended    *database.Session
		server   *httptest.Server
		socket   string
		store    sessionstate.Store
		envByPID map[int]map[string]string
	)

	BeforeAll(func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_session_deliver"})
		var err error
		db, err = database.Open(ctx, database.WithDSN(handle.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		setCaptainDBForTest(db)
		store = sessionstate.Store{Dir: filepath.Join(GinkgoT().TempDir(), "session")}
		previousDeliverer := sessionDeliverer
		sessionDeliverer = deliver.Deliverer{Store: store}
		discoverSessionProcesses = func() ([]agentProcess, error) { return nil, nil }
		readProcessEnvironment = func(_ context.Context, pid int, _ clickyprocess.EnvironmentOptions) (map[string]string, error) {
			env, ok := envByPID[pid]
			if !ok {
				return nil, os.ErrNotExist
			}
			return env, nil
		}
		discoverProcesses = func(context.Context, clickyprocess.SnapshotOptions) (*clickyprocess.Snapshot, error) {
			return clickyprocess.NewSnapshot([]clickyprocess.Process{{PID: livePID, PPID: 1}, {PID: codexPID, PPID: 1}}), nil
		}
		DeferCleanup(func() {
			setCaptainDBForTest(nil)
			sessionDeliverer = previousDeliverer
			discoverSessionProcesses = discoverAgentProcesses
			readProcessEnvironment = clickyprocess.Environment
			discoverProcesses = clickyprocess.Discover
			Expect(db.Close()).To(Succeed())
		})

		live, err = db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: uuid.NewString(), Source: "claude", Provider: "anthropic", HostID: captainHostID(),
		})
		Expect(err).NotTo(HaveOccurred())
		ended, err = db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: uuid.NewString(), Source: "claude", Provider: "anthropic", HostID: captainHostID(),
		})
		Expect(err).NotTo(HaveOccurred())
		now := time.Now().UTC()
		Expect(db.UpsertSessionProcess(ctx, database.SessionProcessInput{
			SessionID: live.ID, HostID: captainHostID(), BootID: "boot", PID: livePID,
			ProcessStartedAt: now.Add(-time.Minute), SampledAt: now, Status: "sleeping", Source: "claude",
		})).To(Succeed())

		dir, err := os.MkdirTemp("/tmp", "deliver")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(os.RemoveAll, dir)
		socket = filepath.Join(dir, "cc.sock")

		mux := http.NewServeMux()
		mux.Handle("/api/v1/sessions/", http.StripPrefix("/api/v1/sessions", SessionHandler()))
		server = httptest.NewServer(mux)
		DeferCleanup(server.Close)
	})

	// hooked writes the state captain-hook records for the live session: this
	// test process stands in for its claude, so its PID passes Live.
	hooked := func(mutate func(*sessionstate.State)) {
		GinkgoHelper()
		self, err := sessionstate.CurrentProcess(os.Getpid())
		Expect(err).NotTo(HaveOccurred())
		_, err = store.Update(live.ProviderSessionID, func(s *sessionstate.State) error {
			*s = sessionstate.State{Provider: "claude", Process: &self,
				Messaging: &sessionstate.Messaging{Socket: socket, Token: "token-acme"}}
			mutate(s)
			return nil
		})
		Expect(err).NotTo(HaveOccurred())
	}
	unhooked := func() {
		GinkgoHelper()
		err := os.Remove(filepath.Join(store.Dir, live.ProviderSessionID+".json"))
		if !os.IsNotExist(err) {
			Expect(err).NotTo(HaveOccurred())
		}
	}

	BeforeEach(func() {
		envByPID = map[int]map[string]string{livePID: {}}
		hooked(func(*sessionstate.State) {})
	})

	deliverTo := func(ctx context.Context, id, body string) (int, string) {
		GinkgoHelper()
		response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+id+"/deliver", body)
		defer response.Body.Close()
		text, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		return response.StatusCode, string(text)
	}

	// listenOnSocket accepts one connection on the session's messaging socket
	// and sends the lines written to it.
	listenOnSocket := func() <-chan []string {
		GinkgoHelper()
		listener, err := net.Listen("unix", socket)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(listener.Close)
		received := make(chan []string, 1)
		go func() {
			defer GinkgoRecover()
			conn, err := listener.Accept()
			Expect(err).NotTo(HaveOccurred())
			defer conn.Close()
			var lines []string
			for scanner := bufio.NewScanner(conn); scanner.Scan(); {
				lines = append(lines, scanner.Text())
			}
			received <- lines
		}()
		return received
	}

	It("writes the framed message into the socket captain-hook recorded", func(ctx SpecContext) {
		received := listenOnSocket()

		status, body := deliverTo(ctx, live.ProviderSessionID, `{"text":"Handle thread acme-1"}`)

		Expect(status).To(Equal(http.StatusAccepted), body)
		var result deliver.Result
		Expect(json.Unmarshal([]byte(body), &result)).To(Succeed())
		Expect(result.Channel).To(Equal(deliver.ChannelClaudeSocket))
		Expect(result.Status).To(Equal(deliver.StatusSent))
		var lines []string
		Eventually(received).Should(Receive(&lines))
		Expect(lines).To(HaveLen(2))
		Expect(lines[0]).To(Equal(`{"token":"token-acme","type":"auth"}`))
		var user struct {
			Message struct{ Content string } `json:"message"`
		}
		Expect(json.Unmarshal([]byte(lines[1]), &user)).To(Succeed())
		Expect(user.Message.Content).To(ContainSubstring("Handle thread acme-1"))
		Expect(hook.MessageIDs(user.Message.Content)).To(Equal([]string{result.MessageID}))
	})

	It("continues the live session over its socket through the message route", func(ctx SpecContext) {
		received := listenOnSocket()
		response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+live.ProviderSessionID+"/message",
			`{"text":"Continue on the current process","messageId":"follow-up"}`)
		defer response.Body.Close()

		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusAccepted), string(body))
		var result map[string]any
		Expect(json.Unmarshal(body, &result)).To(Succeed())
		Expect(result).To(HaveKeyWithValue("channel", "claude-socket"))
		Expect(result).To(HaveKeyWithValue("messageId", "follow-up"))
		Expect(result).NotTo(HaveKey("runId"))
		Eventually(received).Should(Receive(ContainElement(ContainSubstring("Continue on the current process"))))
	})

	It("rejects an unknown worktree recovery before delivering to a live session", func(ctx SpecContext) {
		previousDeliverer := sessionDeliverer
		DeferCleanup(func() { sessionDeliverer = previousDeliverer })
		sessionDeliverer = deliver.Deliverer{Store: store, Dial: func(context.Context, string) (net.Conn, error) {
			Fail("an invalid request must not reach the live session")
			return nil, os.ErrNotExist
		}}
		response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+live.ProviderSessionID+"/message",
			`{"text":"Continue on the current process","worktree":"rebase"}`)
		defer response.Body.Close()

		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusBadRequest), string(body))
		Expect(string(body)).To(ContainSubstring(`unknown worktree recovery "rebase"`))
	})

	It("refuses a permission mode the live session cannot be confirmed to run under, before sending", func(ctx SpecContext) {
		previousDeliverer := sessionDeliverer
		DeferCleanup(func() { sessionDeliverer = previousDeliverer })
		sessionDeliverer = deliver.Deliverer{Store: store, Dial: func(context.Context, string) (net.Conn, error) {
			Fail("a refused permission mode must not reach the live session")
			return nil, os.ErrNotExist
		}}
		response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+live.ProviderSessionID+"/message",
			`{"text":"Continue in plan mode","permissionMode":"plan"}`)
		defer response.Body.Close()

		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusConflict), string(body))
		Expect(string(body)).To(SatisfyAll(ContainSubstring("unrecorded permission mode"), ContainSubstring(`"plan"`)))
	})

	It("queues for the next prompt when the hooked session has no socket, rather than resuming it", func(ctx SpecContext) {
		hooked(func(s *sessionstate.State) { s.Messaging = nil })
		response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+live.ProviderSessionID+"/message", `{"text":"Pick this up next"}`)
		defer response.Body.Close()

		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusAccepted), string(body))
		Expect(string(body)).To(And(ContainSubstring(`"channel":"captain-inbox"`), ContainSubstring(`"status":"queued"`)))
		messages, err := store.Messages(live.ProviderSessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(messages[len(messages)-1].State).To(Equal(sessionstate.MessageQueued))
	})

	It("continues the original terminal over cmux when the session has no captain-hook state", func(ctx SpecContext) {
		unhooked()
		older, newer := time.Now().Add(-time.Hour), time.Now()
		previousDiscovery, previousDeliverer := discoverSessionProcesses, sessionDeliverer
		DeferCleanup(func() {
			discoverSessionProcesses, sessionDeliverer = previousDiscovery, previousDeliverer
		})
		discoverSessionProcesses = func() ([]agentProcess, error) {
			return []agentProcess{
				{PID: livePID + 1, Command: "claude --resume " + live.ProviderSessionID, Source: "claude", StartedAt: &newer},
				{PID: livePID, Command: "claude --session-id " + live.ProviderSessionID, Source: "claude", StartedAt: &older, Surface: &CmuxSurface{SurfaceID: "surface-original"}},
			}, nil
		}
		var calls [][]string
		client := muxclient.NewClient("")
		client.Runner = func(_ context.Context, _, _ string, _ time.Duration, args ...string) (string, error) {
			calls = append(calls, args)
			return "", nil
		}
		sessionDeliverer = deliver.Deliverer{Store: store, Cmux: client}
		response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+live.ID.String()+"/message", `{"text":"Continue in the terminal"}`)
		defer response.Body.Close()

		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusAccepted), string(body))
		Expect(string(body)).To(ContainSubstring(`"channel":"cmux-message"`))
		Expect(calls).To(Equal([][]string{{"agent", "message", "surface-original", "--from", "captain", "--", "Continue in the terminal"}}))
	})

	It("checks resume prerequisites after finding no live process", func(ctx SpecContext) {
		response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+ended.ProviderSessionID+"/message", `{"text":"Resume later"}`)
		defer response.Body.Close()

		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		Expect(response.StatusCode).To(Equal(http.StatusUnprocessableEntity))
		Expect(string(body)).To(ContainSubstring("session has no working directory"))
	})

	DescribeTable("continues an external Codex thread through the message route",
		func(ctx SpecContext, inCmux bool, queueErr error, status int, channel deliver.Channel, errorText string) {
			thread, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
				ProviderSessionID: uuid.NewString(), Source: "codex", Provider: "openai", HostID: captainHostID(),
			})
			Expect(err).NotTo(HaveOccurred())
			const pid = codexPID
			envByPID[pid] = map[string]string{"CODEX_THREAD_ID": thread.ProviderSessionID, deliver.EnvCodexHome: GinkgoT().TempDir()}
			process := agentProcess{PID: pid, Source: "codex", Environment: envByPID[pid]}
			if inCmux {
				process.Surface = &CmuxSurface{SurfaceID: "surface-codex"}
			}
			previousDiscovery, previousDeliverer := discoverSessionProcesses, sessionDeliverer
			DeferCleanup(func() {
				discoverSessionProcesses, sessionDeliverer = previousDiscovery, previousDeliverer
			})
			discoverSessionProcesses = func() ([]agentProcess, error) { return []agentProcess{process}, nil }
			var cmuxCalls [][]string
			client := muxclient.NewClient("")
			client.Runner = func(_ context.Context, _, _ string, _ time.Duration, args ...string) (string, error) {
				cmuxCalls = append(cmuxCalls, args)
				return "", nil
			}
			var queueCalls [][]string
			sessionDeliverer = deliver.Deliverer{Store: store, Cmux: client, Codex: func(_ context.Context, _ string, args ...string) error {
				queueCalls = append(queueCalls, args)
				return queueErr
			}}
			const message = "Continue this Codex thread"
			response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+thread.ProviderSessionID+"/message",
				`{"text":"`+message+`","messageId":"codex-follow-up"}`)
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			Expect(err).NotTo(HaveOccurred())
			Expect(response.StatusCode).To(Equal(status), string(body))
			Expect(queueCalls).To(Equal([][]string{{"queue", "--thread", thread.ProviderSessionID, "--message=" + message}}))
			if channel == deliver.ChannelCmuxMessage {
				Expect(cmuxCalls).To(Equal([][]string{{"agent", "message", "surface-codex", "--from", "captain", "--", message}}))
			} else {
				Expect(cmuxCalls).To(BeEmpty())
			}
			if errorText != "" {
				Expect(string(body)).To(ContainSubstring(errorText))
				return
			}
			var result map[string]any
			Expect(json.Unmarshal(body, &result)).To(Succeed())
			Expect(result).To(And(HaveKeyWithValue("channel", string(channel)), HaveKeyWithValue("status", "queued"), HaveKeyWithValue("messageId", "codex-follow-up"), Not(HaveKey("runId"))))
		},
		Entry("native queue first", true, nil, http.StatusAccepted, deliver.ChannelCodexQueue, ""),
		Entry("cmux when the queue is unavailable", true, exec.ErrNotFound, http.StatusAccepted, deliver.ChannelCmuxMessage, ""),
		Entry("refuse rather than resume a live thread with no reachable channel", false, exec.ErrNotFound, http.StatusUnprocessableEntity, deliver.Channel(""), "no live delivery channel"),
		Entry("report an uncertain queue result without retrying", true, io.ErrUnexpectedEOF, http.StatusBadGateway, deliver.Channel(""), io.ErrUnexpectedEOF.Error()),
	)

	It("refuses a session with no live process rather than resuming it", func(ctx SpecContext) {
		status, body := deliverTo(ctx, ended.ProviderSessionID, `{"text":"hello"}`)
		Expect(status).To(Equal(http.StatusConflict))
		Expect(body).To(ContainSubstring("no live process"))
	})

	Context("delivering or resuming", func() {
		var launched []PromptInvocation
		BeforeEach(func() {
			launched = nil
			previous := launchPromptFunc
			DeferCleanup(func() { launchPromptFunc = previous })
			launchPromptFunc = func(_ context.Context, invocation PromptInvocation) (PromptRunResult, error) {
				launched = append(launched, invocation)
				return PromptRunResult{RunID: "run-1"}, nil
			}
		})
		resuming := func(id string) SessionDelivery {
			resume := PromptInvocation{Reference: "editor-comments"}
			resume.Options.ResumeFallback = "agent:opus"
			return SessionDelivery{SessionID: id, Text: "hello", Resume: &resume}
		}

		It("resumes a session that ended, or that captain does not know, with the fallback model", func(ctx SpecContext) {
			for _, id := range []string{ended.ProviderSessionID, uuid.NewString()} {
				launched = nil
				delivered, err := DeliverOrResume(ctx, resuming(id))
				Expect(err).NotTo(HaveOccurred())
				Expect(delivered).To(Equal(SessionDelivered{Run: &PromptRunResult{RunID: "run-1"}}))
				Expect([]string{launched[0].Options.Resume, launched[0].Options.ResumeFallback}).To(Equal([]string{id, "agent:opus"}))
			}
			_, err := DeliverOrResume(ctx, SessionDelivery{SessionID: ended.ProviderSessionID, Text: "hello"})
			Expect(err).To(MatchError(errSessionNotLive))
		})

		It("never resumes a live session that cannot take the message", func(ctx SpecContext) {
			unhooked()
			_, err := DeliverOrResume(ctx, resuming(live.ProviderSessionID))
			Expect(chatErrorStatus(err)).To(Equal(http.StatusUnprocessableEntity))
			Expect(err).NotTo(MatchError(ErrDeliveryUnconfirmed))
			Expect(launched).To(BeEmpty())
		})

		It("finds a running session captain has not recorded rather than resuming it", func(ctx SpecContext) {
			unrecorded := uuid.NewString()
			previous := discoverSessionProcesses
			DeferCleanup(func() { discoverSessionProcesses = previous })
			discoverSessionProcesses = func() ([]agentProcess, error) {
				return []agentProcess{{Source: "claude", PID: livePID, Command: "claude --resume " + unrecorded}}, nil
			}
			unhooked()
			_, err := DeliverOrResume(ctx, resuming(unrecorded))
			Expect(chatErrorStatus(err)).To(Equal(http.StatusUnprocessableEntity), "%v", err)
			Expect(launched).To(BeEmpty())
		})
	})

	It("lists the sessions whose processes run, whatever the database last sampled", func(ctx SpecContext) {
		previous, snapshot := discoverSessionProcesses, discoverProcesses
		DeferCleanup(func() { discoverSessionProcesses, discoverProcesses = previous, snapshot })
		listed := func() []string {
			result, err := RunSessionList(ctx, SessionListOptions{Live: true, Source: "all", All: true, Full: true})
			Expect(err).NotTo(HaveOccurred())
			ids := []string{}
			for _, record := range result.Sessions {
				ids = append(ids, record.Source+" "+record.ID)
			}
			return ids
		}
		Expect(listed()).To(ContainElement("claude " + live.ProviderSessionID))

		launched := uuid.NewString()
		discoverSessionProcesses = func() ([]agentProcess, error) {
			return []agentProcess{{Source: "claude", PID: livePID, Command: "claude --resume " + launched, SessionID: launched}}, nil
		}
		Expect(listed()).To(And(ContainElement("claude "+launched), Not(ContainElement("claude "+live.ProviderSessionID))), "the process runs another session than the one sampled")

		discoverSessionProcesses = func() ([]agentProcess, error) { return nil, nil }
		discoverProcesses = func(context.Context, clickyprocess.SnapshotOptions) (*clickyprocess.Snapshot, error) {
			return clickyprocess.NewSnapshot(nil), nil
		}
		Expect(listed()).NotTo(ContainElement("claude "+live.ProviderSessionID), "its process exited")
	})

	It("refuses a PID that now belongs to another session", func(ctx SpecContext) {
		unhooked()
		envByPID[livePID]["CLAUDE_CODE_SESSION_ID"] = ended.ProviderSessionID
		status, body := deliverTo(ctx, live.ProviderSessionID, `{"text":"hello"}`)
		Expect(status).To(Equal(http.StatusConflict))
		Expect(body).To(ContainSubstring("now runs session " + ended.ProviderSessionID))
	})

	It("does not trust the state file of an agent process that has exited", func(ctx SpecContext) {
		exited := exec.Command("true")
		Expect(exited.Run()).To(Succeed())
		hooked(func(s *sessionstate.State) {
			s.Process = &sessionstate.Process{PID: exited.Process.Pid, StartedAt: time.Now()}
		})
		status, body := deliverTo(ctx, live.ProviderSessionID, `{"text":"hello"}`)
		Expect(status).To(Equal(http.StatusUnprocessableEntity), body)
		Expect(body).To(ContainSubstring("no captain-hook state"))
	})

	It("answers 422 naming what is missing for a live session with neither captain-hook state nor a cmux pane", func(ctx SpecContext) {
		unhooked()
		status, body := deliverTo(ctx, live.ProviderSessionID, `{"text":"hello"}`)
		Expect(status).To(Equal(http.StatusUnprocessableEntity))
		Expect(body).To(ContainSubstring("no captain-hook state"))
	})

	It("lists delivered messages with the channel that carried them", func(ctx SpecContext) {
		hooked(func(s *sessionstate.State) { s.Messaging = nil })
		status, body := deliverTo(ctx, live.ProviderSessionID, `{"text":"List me"}`)
		Expect(status).To(Equal(http.StatusAccepted), body)
		var delivered deliver.Result
		Expect(json.Unmarshal([]byte(body), &delivered)).To(Succeed())

		response, err := http.Get(server.URL + "/api/v1/sessions/" + live.ProviderSessionID + "/messages")
		Expect(err).NotTo(HaveOccurred())
		defer response.Body.Close()
		Expect(response.StatusCode).To(Equal(http.StatusOK))
		var listed SessionMessagesResponse
		Expect(json.NewDecoder(response.Body).Decode(&listed)).To(Succeed())
		last := listed.Messages[len(listed.Messages)-1]
		Expect(last.ID).To(Equal(delivered.MessageID))
		Expect(last.Text).To(Equal("List me"))
		Expect(last.State).To(Equal(sessionstate.MessageQueued))
	})

	It("stores a host's metadata under its own owner beside the other owners'", func(ctx SpecContext) {
		put := func(owner, body string) int {
			request, err := http.NewRequestWithContext(ctx, http.MethodPut,
				server.URL+"/api/v1/sessions/"+live.ProviderSessionID+"/metadata/"+owner, strings.NewReader(body))
			Expect(err).NotTo(HaveOccurred())
			response, err := http.DefaultClient.Do(request)
			Expect(err).NotTo(HaveOccurred())
			defer response.Body.Close()
			return response.StatusCode
		}
		Expect(put("gavel", `{"threads":["e7d54364"]}`)).To(Equal(http.StatusNoContent))
		Expect(put("acme-ui", `{"tab":"review"}`)).To(Equal(http.StatusNoContent))
		Expect(put("gavel", `{"threads":["e7d54364","66b33809"]}`)).To(Equal(http.StatusNoContent))
		Expect(put("Not Valid", `{}`)).To(Equal(http.StatusBadRequest))
		Expect(put("gavel", `not json`)).To(Equal(http.StatusBadRequest))

		saved, err := store.Load(live.ProviderSessionID)
		Expect(err).NotTo(HaveOccurred())
		Expect(saved.Metadata).To(HaveLen(2))
		Expect(saved.Metadata["gavel"]).To(MatchJSON(`{"threads":["e7d54364","66b33809"]}`))
		Expect(saved.Metadata["acme-ui"]).To(MatchJSON(`{"tab":"review"}`))
	})

	It("requires message text", func(ctx SpecContext) {
		status, body := deliverTo(ctx, live.ProviderSessionID, `{"text":"  "}`)
		Expect(status).To(Equal(http.StatusBadRequest))
		Expect(body).To(ContainSubstring("message text is required"))
	})

	DescribeTable("falls back to the recorded pane after an unreadable environment only while the process runs",
		func(ctx SpecContext, source string, state string) {
			unhooked()
			const pid = livePID + 3
			started := time.Now().Add(-time.Minute)
			running := state == "running"
			previousDiscovery, previousSnapshot := discoverSessionProcesses, discoverProcesses
			DeferCleanup(func() {
				discoverSessionProcesses, discoverProcesses = previousDiscovery, previousSnapshot
			})
			discoverSessionProcesses = func() ([]agentProcess, error) {
				return []agentProcess{{
					PID: pid, Source: source, StartedAt: &started, Command: source + " --session-id " + live.ProviderSessionID,
					Environment: map[string]string{"CLAUDE_CODE_SESSION_ID": live.ProviderSessionID},
					Surface:     &CmuxSurface{SurfaceID: "surface-recorded"},
				}}, nil
			}
			discoverProcesses = func(context.Context, clickyprocess.SnapshotOptions) (*clickyprocess.Snapshot, error) {
				switch state {
				case "exited":
					return clickyprocess.NewSnapshot(nil), nil
				case "reused":
					// A later process holds the PID, with no messaging children.
					reused := started.Add(time.Second)
					return clickyprocess.NewSnapshot([]clickyprocess.Process{{PID: pid, PPID: 1, StartedAt: &reused}}), nil
				}
				// The child's environment is unreadable, as when permission is denied.
				return clickyprocess.NewSnapshot([]clickyprocess.Process{
					{PID: pid, PPID: 1, StartedAt: &started},
					{PID: pid + 1, PPID: pid, EnvironmentError: "permission denied"},
				}), nil
			}
			item, err := resolveSessionItem(ctx, live.ProviderSessionID)
			Expect(err).NotTo(HaveOccurred())
			item.Summary.Source = source

			target, err := liveDeliveryTarget(ctx, item)

			if running {
				Expect(err).NotTo(HaveOccurred())
				Expect(target.Surface).To(Equal(&CmuxSurface{SurfaceID: "surface-recorded"}))
				return
			}
			var chatErr chatHTTPError
			Expect(errors.As(err, &chatErr)).To(BeTrue(), "%v", err)
			Expect(chatErr.status).To(Equal(http.StatusConflict))
		},
		Entry("claude still running", "claude", "running"),
		Entry("claude exited", "claude", "exited"),
		Entry("claude's PID reused by a later process", "claude", "reused"),
		Entry("codex still running", "codex", "running"),
		Entry("codex exited", "codex", "exited"),
		Entry("codex's PID reused by a later process", "codex", "reused"),
	)

	It("targets the current workspace when a live terminal has moved", func(ctx SpecContext) {
		unhooked()
		previousDiscovery, previousSurfaces := discoverSessionProcesses, discoverCmuxSurfaces
		DeferCleanup(func() {
			discoverSessionProcesses, discoverCmuxSurfaces = previousDiscovery, previousSurfaces
		})
		discoverSessionProcesses = func() ([]agentProcess, error) {
			return []agentProcess{{PID: livePID, Surface: &CmuxSurface{
				SurfaceID: "surface-moved", WorkspaceID: "workspace-original",
			}}}, nil
		}
		discoverCmuxSurfaces = func() (map[string]cmux.Surface, error) {
			return map[string]cmux.Surface{"surface-moved": {
				ID: "surface-moved", Ref: "surface:42", WorkspaceID: "workspace-current", Workspace: "Current",
			}}, nil
		}

		item, err := resolveSessionItem(ctx, live.ProviderSessionID)
		Expect(err).NotTo(HaveOccurred())
		target, err := liveDeliveryTarget(ctx, item)

		Expect(err).NotTo(HaveOccurred())
		Expect(target.Surface).To(Equal(&CmuxSurface{
			SurfaceID: "surface-moved", SurfaceRef: "surface:42", WorkspaceID: "workspace-current", Workspace: "Current",
		}))
	})
})
