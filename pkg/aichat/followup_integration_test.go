package aichat_test

import (
	"net/http"
	"net/http/httptest"
	"time"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Durable prompt delivery", func() {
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
		Expect(call("", "", time.Time{})).To(ContainSubstring("remove"))
		call("remove", "cancel", until)
		call("short", "queue", time.Now().Add(250*time.Millisecond))
		Eventually(func() string { return call("", "", time.Time{}) }).ShouldNot(ContainSubstring("short"))
		requests, err := db.ListTurnRequests(ctx, database.TurnRequestFilter{SessionID: uuid.MustParse(thread.ID)})
		Expect(err).NotTo(HaveOccurred())
		Expect(requests).To(HaveLen(2))
		Expect(requests[0].State).To(Equal(database.TurnRequestStateCancelled))
		Expect(requests[1].State).To(Equal(database.TurnRequestStateExpired))
		call("deliver", "queue", until)
		rows, err := db.PendingPrompts(ctx, uuid.MustParse(thread.ID))
		Expect(err).NotTo(HaveOccurred())
		Expect(rows).To(HaveLen(1))
		row := rows[0]
		row.Response = map[string]any{"claim": "queue"}
		Expect(db.ChangePrompt(ctx, row)).To(Succeed())
		Expect(db.ChangePrompt(ctx, row)).To(MatchError(database.ErrTurnRequestConflict))
		row.Version++
		row.State = database.TurnRequestStateDelivered
		Expect(db.ChangePrompt(ctx, row)).To(Succeed())
		Expect(call("", "", time.Time{})).NotTo(ContainSubstring("deliver"))
	})
})
