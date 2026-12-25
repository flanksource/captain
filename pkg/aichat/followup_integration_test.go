package aichat_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"time"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Durable prompt delivery", func() {
	It("records automatic steering once and retains the original expiry on a refused steer", func(ctx SpecContext) {
		testDB := dbtest.ForGinkgo(dbtest.Options{Name: "captain_automatic_steer"})
		db, err := database.Open(ctx, database.WithDSN(testDB.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		store, err := aichat.NewDatabaseThreadStore(db)
		Expect(err).NotTo(HaveOccurred())
		thread, err := store.Create(ctx, "Steering")
		Expect(err).NotTo(HaveOccurred())
		authority, err := aichat.NewDatabaseExecutionAuthority(db)
		Expect(err).NotTo(HaveOccurred())
		events := make(chan api.Event, 1)
		provider := &steeringChatProvider{&fakeStreamingProvider{}, make(chan string, 2)}
		provider.execute = func(context.Context, api.Spec) (<-chan api.Event, error) { return events, nil }
		handler := aichat.NewService(aichat.ServiceOptions{
			Resolver: &fakeResolver{provider: provider}, Threads: aichat.FixedThreadStore(store), Authority: authority,
		}).Handler()
		req := requestJSON(http.MethodPost, "/api/chat", aichat.ChatRequest{
			ID: thread.ID, ThreadID: thread.ID, Trigger: "submit-message", Runtime: &api.Model{Name: "openai/test-model", Mode: api.ModeAPI},
			Messages: []aichat.UIMessage{{ID: "first", Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: "Review"}}}},
		})
		done := make(chan struct{})
		go func() {
			defer close(done)
			handler.ServeHTTP(httptest.NewRecorder(), req.WithContext(ctx))
		}()
		DeferCleanup(func() {
			close(events)
			Eventually(done, 10*time.Second).Should(BeClosed())
		})
		path := "/api/chat/sessions/" + thread.ID
		Eventually(func() string {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, httptest.NewRequest(http.MethodGet, path+"/chat", nil))
			return out.Body.String()
		}, 10*time.Second).Should(ContainSubstring(`"steer":true`))
		until := time.Now().Add(10 * time.Minute).Truncate(time.Second)
		send := func(id string) string {
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, requestJSON(http.MethodPost, path+"/message", map[string]any{"messageId": id, "text": id, "expiresAt": until}))
			Expect(out.Code).To(Equal(202), out.Body.String())
			return out.Body.String()
		}
		Expect(send("automatic")).To(ContainSubstring(`"status":"steered"`))
		Expect(send("between")).To(ContainSubstring(`"status":"queued"`))
		rows, err := db.PendingPrompts(ctx, uuid.MustParse(thread.ID))
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(HaveLen(1))
		Expect(rows[0].IdempotencyKey).To(Equal("prompt:between"))
		Expect(*rows[0].ExpiresAt).To(BeTemporally("==", until))
		Expect(rows[0].TurnID).To(BeNil())
		stored, err := store.Get(ctx, thread.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(stored.Messages).To(ContainElement(HaveField("ID", "automatic")))
	})

	It("resumes a migrated pre-start claim without duplicating its recorded input", func(ctx SpecContext) {
		testDB := dbtest.ForGinkgo(dbtest.Options{Name: "captain_prompt_upgrade"})
		db, err := database.Open(ctx, database.WithDSN(testDB.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		store, err := aichat.NewDatabaseThreadStore(db)
		Expect(err).NotTo(HaveOccurred())
		thread, err := store.Create(ctx, "Upgrade")
		Expect(err).NotTo(HaveOccurred())
		message := aichat.UIMessage{ID: "queued", Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: "Review"}}}
		Expect(store.AppendMessage(ctx, thread.ID, message)).To(Succeed())
		Expect(db.Gorm().Exec(`INSERT INTO captain_turn_requests
			(session_id,kind,request,response,idempotency_key,expires_at)
			SELECT session_id,'prompt',jsonb_build_object('id',session_id,'threadId',session_id,'trigger','submit-message',
				'model','openai/test-model','messages',jsonb_build_array(jsonb_build_object('id',provider_message_id,'role',role,'parts',parts))),
				'{"claim":"queue"}','prompt:queued',now()+interval '1 hour'
			FROM captain_messages WHERE session_id=? AND provider_message_id='queued'`, thread.ID).Error).NotTo(HaveOccurred())
		script, err := os.ReadFile("../../migrations/scripts/89_queued_prompts.sql")
		Expect(err).NotTo(HaveOccurred())
		Expect(db.Gorm().Exec(string(script)).Error).NotTo(HaveOccurred())
		provider := &fakeStreamingProvider{events: []api.Event{{Kind: api.EventResult, Success: true, Model: "test-model"}}}
		authority, err := aichat.NewDatabaseExecutionAuthority(db)
		Expect(err).NotTo(HaveOccurred())
		h := aichat.NewService(aichat.ServiceOptions{Threads: aichat.FixedThreadStore(store), Authority: authority, Resolver: &fakeResolver{provider: provider}}).Handler()
		out := httptest.NewRecorder()
		message.ID = "trigger"
		h.ServeHTTP(out, requestJSON(http.MethodPost, "/api/chat", aichat.ChatRequest{
			ID: thread.ID, ThreadID: thread.ID, Trigger: "submit-message", Model: "openai/test-model", Messages: []aichat.UIMessage{message},
		}))
		Expect(out.Code).To(Equal(200), out.Body.String())
		Eventually(func() string {
			var state string
			Expect(db.Gorm().Raw("SELECT state FROM captain_queued_prompts WHERE session_id=?", thread.ID).Scan(&state).Error).NotTo(HaveOccurred())
			return state
		}, 5*time.Second).Should(Equal("delivered"))
		Eventually(func() int {
			stored, err := store.Get(ctx, thread.ID)
			Expect(err).NotTo(HaveOccurred())
			return len(stored.Messages)
		}).Should(Equal(4))
		Eventually(func() string {
			state := httptest.NewRecorder()
			h.ServeHTTP(state, httptest.NewRequest(http.MethodGet, "/api/chat/sessions/"+thread.ID+"/chat", nil))
			return state.Body.String()
		}).Should(ContainSubstring(`"status":"idle"`))
		Expect(provider.specs).To(HaveLen(2))
	})
	It("retries a failed provider start after restart and repairs accepted history without resending", func(ctx SpecContext) {
		testDB := dbtest.ForGinkgo(dbtest.Options{Name: "captain_prompt_restart"})
		db, err := database.Open(ctx, database.WithDSN(testDB.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		store, err := aichat.NewDatabaseThreadStore(db)
		Expect(err).NotTo(HaveOccurred())
		thread, err := store.Create(ctx, "Retry")
		Expect(err).NotTo(HaveOccurred())
		session := uuid.MustParse(thread.ID)
		authority, err := aichat.NewDatabaseExecutionAuthority(db)
		Expect(err).NotTo(HaveOccurred())
		provider := &fakeStreamingProvider{}
		run := func(id string) http.Handler {
			h := aichat.NewService(aichat.ServiceOptions{Threads: aichat.FixedThreadStore(store), Authority: authority, Resolver: &fakeResolver{provider: provider}}).Handler()
			out := httptest.NewRecorder()
			h.ServeHTTP(out, requestJSON(http.MethodPost, "/api/chat", aichat.ChatRequest{
				ID: thread.ID, ThreadID: thread.ID, Trigger: "submit-message",
				Runtime:  &api.Model{Name: "openai/test-model", Mode: api.ModeAPI},
				Messages: []aichat.UIMessage{{ID: id, Role: "user", Parts: []aichat.UIPart{{Type: "text", Text: id}}}},
			}))
			Expect(out.Code).To(Equal(200), out.Body.String())
			return h
		}
		provider.execute = func(context.Context, api.Spec) (<-chan api.Event, error) {
			if len(provider.specs) == 2 {
				return nil, errors.New("startup rejected")
			}
			ch := make(chan api.Event, 1)
			ch <- api.Event{Kind: api.EventResult, Success: true, Model: "test-model"}
			close(ch)
			return ch, nil
		}
		Expect(store.SetRuntime(ctx, thread.ID, api.Model{Name: "test-model", Provider: api.OpenAI, Mode: api.ModeAPI})).To(Succeed())
		path := "/api/chat/sessions/" + thread.ID
		for _, id := range []string{"accepted", "retry"} {
			out := httptest.NewRecorder()
			h := aichat.NewService(aichat.ServiceOptions{Threads: aichat.FixedThreadStore(store)}).Handler()
			h.ServeHTTP(out, requestJSON(http.MethodPost, path+"/message", map[string]string{"delivery": "queue", "messageId": id, "text": id}))
			Expect(out.Code).To(Equal(202), out.Body.String())
		}
		rows, err := db.PendingPrompts(ctx, session)
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(HaveLen(2))
		owner, err := db.ClaimPrompt(ctx, rows[0])
		Expect(err).NotTo(HaveOccurred())
		rows[0].State = database.PromptAccepted
		Expect(owner.Commit(rows[0])).To(Succeed())
		h := run("first")
		Eventually(func() string {
			out := httptest.NewRecorder()
			h.ServeHTTP(out, httptest.NewRequest(http.MethodGet, path+"/chat", nil))
			return out.Body.String()
		}, 5*time.Second).Should(ContainSubstring("startup rejected"))
		users := func() []string {
			current, err := store.Get(ctx, thread.ID)
			Expect(err).NotTo(HaveOccurred())
			var ids []string
			for _, msg := range current.Messages {
				if msg.Role == "user" {
					ids = append(ids, msg.ID)
				}
			}
			return ids
		}
		Expect(users()).To(Equal([]string{"accepted", "first"}))
		h = run("second")
		Eventually(users, 5*time.Second).Should(Equal([]string{"accepted", "first", "second", "retry"}))
		Eventually(func() string {
			out := httptest.NewRecorder()
			h.ServeHTTP(out, httptest.NewRequest(http.MethodGet, path+"/chat", nil))
			return out.Body.String()
		}).Should(ContainSubstring(`"status":"idle"`))
		Expect(provider.specs).To(HaveLen(4))
	})
	It("restores pending prompts and isolates expiry and cancellation from approvals", func(ctx SpecContext) {
		testDB := dbtest.ForGinkgo(dbtest.Options{Name: "captain_chat_prompts"})
		db, err := database.Open(ctx, database.WithDSN(testDB.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(db.Close)
		store, err := aichat.NewDatabaseThreadStore(db)
		Expect(err).NotTo(HaveOccurred())
		thread, err := store.Create(ctx, "Review")
		Expect(err).NotTo(HaveOccurred())
		path := "/api/chat/sessions/" + thread.ID
		call := func(id, delivery string, expiry time.Time) string {
			h := aichat.NewService(aichat.ServiceOptions{Threads: aichat.FixedThreadStore(store)}).Handler()
			out := httptest.NewRecorder()
			if id == "" {
				h.ServeHTTP(out, httptest.NewRequest(http.MethodGet, path+"/chat", nil))
				Expect(out.Code).To(Equal(200))
			} else {
				h.ServeHTTP(out, requestJSON(http.MethodPost, path+"/message", map[string]any{"delivery": delivery, "messageId": id, "text": id, "expiresAt": expiry}))
				Expect(out.Code).To(Equal(202), out.Body.String())
			}
			return out.Body.String()
		}
		until := time.Now().Add(time.Minute)
		call("remove", "queue", until)
		call("remove", "queue", until)
		reopened, err := database.Open(ctx, database.WithDSN(testDB.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(reopened.Close)
		Expect(reopened.Transaction(ctx, func(tx *database.DB) error {
			if err := tx.Gorm().Exec("SET TRANSACTION READ ONLY").Error; err != nil {
				return err
			}
			rows, err := tx.PendingPrompts(ctx, uuid.MustParse(thread.ID))
			Expect(rows).To(HaveLen(1))
			return err
		})).To(Succeed())
		Expect(call("", "", time.Time{})).To(ContainSubstring("remove"))
		call("remove", "cancel", until)
		call("unknown", "queue", until)
		attempts, err := db.PendingPrompts(ctx, uuid.MustParse(thread.ID))
		Expect(err).NotTo(HaveOccurred())
		Expect(attempts).To(HaveLen(1))
		claim, err := db.ClaimPrompt(ctx, attempts[0])
		Expect(err).NotTo(HaveOccurred())
		attempts[0].State = "unresolved"
		Expect(claim.Commit(attempts[0])).To(Succeed())
		Expect(call("", "", time.Time{})).To(ContainSubstring(`"unresolved":["unknown"]`))
		_, err = db.ClaimPrompt(ctx, attempts[0])
		Expect(err).To(MatchError(database.ErrTurnRequestConflict))
		call("short", "queue", time.Now().Add(250*time.Millisecond))
		Eventually(func() string { return call("", "", time.Time{}) }).ShouldNot(ContainSubstring("short"))
		requests, err := db.ListTurnRequests(ctx, database.TurnRequestFilter{SessionID: uuid.MustParse(thread.ID)})
		Expect(err).NotTo(HaveOccurred())
		Expect(requests).To(BeEmpty())
		var state string
		Expect(db.Gorm().Raw("SELECT state FROM captain_queued_prompts WHERE session_id = ? AND idempotency_key = 'prompt:short'", thread.ID).Scan(&state).Error).NotTo(HaveOccurred())
		Expect(state).To(Equal("pending"))
		call("deliver", "queue", until)
		Expect(db.Gorm().Raw("SELECT state FROM captain_queued_prompts WHERE session_id = ? AND idempotency_key = 'prompt:short'", thread.ID).Scan(&state).Error).NotTo(HaveOccurred())
		Expect(state).To(Equal("expired"))
		rows, err := db.PendingPrompts(ctx, uuid.MustParse(thread.ID))
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(HaveLen(1))
		row := rows[0]
		owner, err := db.ClaimPrompt(ctx, row)
		Expect(err).NotTo(HaveOccurred())
		_, err = db.ClaimPrompt(ctx, row)
		Expect(err).To(MatchError(database.ErrTurnRequestConflict))
		Expect(owner.Release()).To(Succeed())
		owner, err = db.ClaimPrompt(ctx, row)
		Expect(err).NotTo(HaveOccurred())
		row.State = database.PromptAccepted
		Expect(owner.Commit(row)).To(Succeed())
		Expect(db.ChangePrompt(ctx, row, database.TurnRequestStatePending)).To(MatchError(database.ErrTurnRequestConflict))
		row.Version++
		row.State = database.TurnRequestStateDelivered
		Expect(db.ChangePrompt(ctx, row, database.PromptAccepted)).To(Succeed())
		Expect(call("", "", time.Time{})).NotTo(ContainSubstring("deliver"))
	})
})
