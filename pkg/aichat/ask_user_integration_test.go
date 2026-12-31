package aichat_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"time"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/aimock"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/commons-db/dbtest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func questionService(ctx context.Context, name, apiURL string, tools aichat.ToolProvider) *aichat.Service {
	testDB := dbtest.ForGinkgo(dbtest.Options{Name: "captain_aichat_ask_" + name})
	db, err := database.Open(ctx, database.WithDSN(testDB.DSN()), database.WithMigrations())
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(db.Close)
	store, err := aichat.NewDatabaseThreadStore(db)
	Expect(err).NotTo(HaveOccurred())
	authority, err := aichat.NewDatabaseExecutionAuthority(db)
	Expect(err).NotTo(HaveOccurred())
	return aichat.NewService(aichat.ServiceOptions{
		Resolver: realChatResolver{}, Threads: aichat.FixedThreadStore(store), Authority: authority,
		Profile: aichat.RuntimeProfileProviderFunc(func(context.Context, ...aichat.RuntimeProfileOption) (aichat.RuntimeProfile, error) {
			return aichat.RuntimeProfile{ProviderConfig: api.Config{APIURL: apiURL, APIKey: aimock.DummyKey}}, nil
		}),
		Tools: tools,
	})
}

var _ = Describe("Chat questions", func() {
	accounts := aichat.StaticToolProvider([]api.ToolDefinition{{
		Name: "accounts_list", DefaultPermission: api.ToolPolicyAllow,
		Handler: func(context.Context, map[string]any) (any, error) { return []string{}, nil },
	}})

	It("resumes the host's ask_user as an ordinary tool with its original input", func(ctx SpecContext) {
		runtime := lifecycleRuntime{model: api.Model{Name: "gpt-5", Mode: api.ModeAPI},
			protocol: aimock.SectionOpenAI, scenario: "chat-question-flows.yaml"}
		mock := startLifecycleMock(runtime)
		DeferCleanup(mock.server.Close)
		calls := make(chan map[string]any, 1)
		host := aichat.StaticToolProvider([]api.ToolDefinition{{
			Name: aichat.AskUserToolName, DefaultPermission: api.ToolPolicyAsk,
			Handler: func(_ context.Context, input map[string]any) (any, error) {
				calls <- input
				return "host response", nil
			},
		}})
		server := httptest.NewServer(questionService(ctx, "host", mock.apiURL, host).Handler())
		DeferCleanup(server.Close)
		client := server.Client()
		thread := createLifecycleSession(ctx, client, server.URL, "Host")
		result := sendLifecycleChat(ctx, client, server.URL, thread.ID, runtime.model, nil, "host", "Ask which account to update")
		Expect(result.status).To(Equal(http.StatusOK), string(result.body))
		pending := getLifecycleSession(ctx, client, server.URL, thread.ID).Requests
		Expect(pending).To(HaveLen(1))
		url := server.URL + "/api/chat/sessions/" + thread.ID + "/approvals/" + pending[0].ID
		decision := postLifecycleJSON(ctx, client, http.MethodPost, url, map[string]any{"approved": true})
		Expect(decision.status).To(Equal(http.StatusOK), string(decision.body))
		Expect(calls).To(Receive(And(HaveKey("questions"), Not(HaveKey("answers")))))
	})

	DescribeTable("returns malformed questions to the model without creating an approval",
		func(ctx SpecContext, runtime lifecycleRuntime) {
			mock := startLifecycleMock(runtime)
			DeferCleanup(mock.server.Close)
			server := httptest.NewServer(questionService(ctx, runtime.name, mock.apiURL, accounts).Handler())
			DeferCleanup(server.Close)
			client := server.Client()
			thread := createLifecycleSession(ctx, client, server.URL, "Question")
			result := sendLifecycleChat(ctx, client, server.URL, thread.ID, runtime.model, nil, "malformed", "Ask an unreadable question")
			Expect(result.status).To(Equal(http.StatusOK), string(result.body))
			Expect(getLifecycleSession(ctx, client, server.URL, thread.ID).Requests).To(BeEmpty())
			Expect(lifecycleRequestsJSON(mock.server.Requests())).To(ContainSubstring("question 1"))
			Expect(string(result.body)).To(And(ContainSubstring(`"type":"tool-output-error"`), ContainSubstring(`"success":true`)))
		},
		Entry("OpenAI", lifecycleRuntime{name: "bad_openai", model: api.Model{Name: "gpt-5", Mode: api.ModeAPI},
			protocol: aimock.SectionOpenAI, scenario: "chat-question-flows.yaml"}),
		Entry("Anthropic", lifecycleRuntime{name: "bad_anthropic", model: api.Model{Name: "claude-sonnet-4-6", Mode: api.ModeAPI},
			protocol: aimock.SectionAnthropic, scenario: "chat-question-flows.yaml"}),
	)

	DescribeTable("asks through ask_user and continues with the person's answer",
		func(ctx SpecContext, runtime lifecycleRuntime) {
			if runtime.agent {
				if os.Getenv("CAPTAIN_AIMOCK_AGENT_E2E") != "1" {
					Skip("set CAPTAIN_AIMOCK_AGENT_E2E=1 to run real agent processes")
				}
				for _, binary := range runtime.binaries {
					_, err := exec.LookPath(binary)
					Expect(err).NotTo(HaveOccurred())
				}
				GinkgoT().Setenv(runtime.configEnv, GinkgoT().TempDir())
			}
			GinkgoT().Setenv(api.MonitorHooksEnv, "off")
			mock := startLifecycleMock(runtime)
			DeferCleanup(mock.server.Close)
			var catalogRemoved atomic.Bool
			tools := aichat.ToolProviderFunc(func(ctx context.Context) (aichat.ToolSet, error) {
				if catalogRemoved.Load() {
					return aichat.ToolSet{}, nil
				}
				return accounts.ToolSet(ctx)
			})
			server := httptest.NewServer(questionService(ctx, runtime.name, mock.apiURL, tools).Handler())
			DeferCleanup(server.Close)
			client := server.Client()
			thread := createLifecycleSession(ctx, client, server.URL, "Question")
			chat := make(chan httpResult, 1)
			go func() {
				chat <- sendLifecycleChat(ctx, client, server.URL, thread.ID, runtime.model, nil, "user-ask", "Ask which account to update")
			}()

			var pending session.Session
			Eventually(func(g Gomega) {
				pending = getLifecycleSession(ctx, client, server.URL, thread.ID)
				g.Expect(pending.Requests).To(HaveLen(1), lifecycleRequestsJSON(mock.server.Requests()))
			}).WithTimeout(60 * time.Second).Should(Succeed())
			raw, err := json.Marshal(pending.Requests[0])
			Expect(err).NotTo(HaveOccurred())
			Expect(string(raw)).To(ContainSubstring(`"kind":"question"`))
			approval := server.URL + "/api/chat/sessions/" + thread.ID + "/approvals/" + pending.Requests[0].ID

			// The built-in question must still resume when the host catalog disappears.
			catalogRemoved.Store(true)
			answer := func(answers map[string]any) httpResult {
				return postLifecycleJSON(ctx, client, http.MethodPost, approval,
					map[string]any{"approved": true, "updatedInput": map[string]any{"answers": answers}})
			}
			refused := answer(map[string]any{"Which colour?": "Red"})
			Expect(refused.status).To(Equal(http.StatusBadRequest), string(refused.body))
			unanswered := postLifecycleJSON(ctx, client, http.MethodPost, approval, map[string]any{"approved": true})
			Expect(unanswered.status).To(Equal(http.StatusBadRequest), string(unanswered.body))
			Eventually(func(g Gomega) {
				decision := answer(map[string]any{"Which account?": "Savings"})
				g.Expect(decision.status).To(Equal(http.StatusOK), string(decision.body))
			}).WithTimeout(30 * time.Second).Should(Succeed())

			Eventually(func(g Gomega) {
				encoded, err := json.Marshal(getLifecycleSession(ctx, client, server.URL, thread.ID).Messages)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(string(encoded)).To(ContainSubstring("Continuing with the chosen account."))
			}).WithTimeout(60 * time.Second).Should(Succeed())
			Eventually(chat).WithTimeout(30 * time.Second).Should(Receive())

			requests := mock.server.Requests()
			encoded, err := json.Marshal(requests)
			Expect(err).NotTo(HaveOccurred())
			transcript := string(encoded)
			Expect(transcript).NotTo(ContainSubstring("This run cannot receive answers"))
			if runtime.agent {
				Expect(transcript).To(ContainSubstring("use ask_user and wait for the answer"))
			}
			last := lifecycleRequestsJSON(requests[len(requests)-1:])
			Expect(last).To(MatchRegexp(`answer.{1,20}Savings`))
		},
		Entry("Anthropic API", lifecycleRuntime{
			name: "anthropic_api", model: api.Model{Name: "claude-sonnet-4-6", Mode: api.ModeAPI},
			protocol: aimock.SectionAnthropic, scenario: "chat-question-flows.yaml",
		}),
		Entry("OpenAI API", lifecycleRuntime{
			name: "openai_api", model: api.Model{Name: "gpt-5", Mode: api.ModeAPI},
			protocol: aimock.SectionOpenAI, scenario: "chat-question-flows.yaml",
		}),
		Entry("Claude Agent", lifecycleRuntime{
			name: "claude_agent", model: api.Model{Name: "claude-sonnet-5", Mode: api.ModeAgent},
			protocol: aimock.SectionAnthropic, agent: true, binaries: []string{"npm", "claude"},
			scenario: "chat-agent-question-flows.yaml", configEnv: "CLAUDE_CONFIG_DIR",
		}),
		Entry("Codex Agent", lifecycleRuntime{
			name: "codex_agent", model: api.Model{Name: "gpt-5.6-sol", Mode: api.ModeAgent},
			protocol: aimock.SectionOpenAI, agent: true, binaries: []string{"codex"},
			scenario: "chat-agent-question-flows.yaml", configEnv: "CODEX_HOME",
		}),
	)
})
