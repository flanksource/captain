package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// A reader of a long live session loads its tail, follows only what comes
// after it, and pages older history on demand: ?tail=, ?follow=1&after= and
// ?before= are those three reads.
var _ = Describe("SessionHandler transcript paging", Ordered, func() {
	const messages = 6
	var (
		server  *httptest.Server
		pagedID string
	)

	BeforeAll(func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_session_paging"})
		db, err := database.Open(ctx, database.WithDSN(handle.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		setCaptainDBForTest(db)
		DeferCleanup(func() {
			setCaptainDBForTest(nil)
			Expect(db.Close()).To(Succeed())
		})

		paged, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{Source: "aichat", Provider: "captain", HostID: captainHostID()})
		Expect(err).NotTo(HaveOccurred())
		pagedID = paged.ID.String()
		for i := range messages {
			Expect(db.PutChatMessage(ctx, database.PutChatMessageInput{
				SessionID: paged.ID, ProviderMessageID: fmt.Sprintf("p-%d", i), Role: "assistant",
				Parts: json.RawMessage(fmt.Sprintf(`[{"type":"text","text":"paged %d"}]`, i)),
			})).To(Succeed())
		}

		mux := http.NewServeMux()
		mux.Handle("/api/captain/sessions/", http.StripPrefix("/api/captain/sessions", SessionHandler()))
		server = httptest.NewServer(mux)
		DeferCleanup(server.Close)
	})

	read := func(ctx context.Context, query string) (int, []string, string) {
		GinkgoHelper()
		response := getSession(ctx, server.URL+"/api/captain/sessions/"+pagedID+query, "application/json")
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())
		if response.StatusCode != http.StatusOK {
			return response.StatusCode, nil, string(body)
		}
		var detail session.Session
		Expect(json.Unmarshal(body, &detail)).To(Succeed())
		ids := []string{}
		for _, message := range detail.Messages {
			ids = append(ids, message.ID)
		}
		return response.StatusCode, ids, string(body)
	}

	DescribeTable("windows the JSON read",
		func(ctx SpecContext, query string, want []string) {
			status, ids, body := read(ctx, query)
			Expect(status).To(Equal(http.StatusOK), body)
			Expect(ids).To(Equal(want))
		},
		Entry("the newest rows under ?tail=", "?tail=2", []string{"p-4", "p-5"}),
		Entry("the rows just before a message under ?before=&limit=", "?before=p-4&limit=2", []string{"p-2", "p-3"}),
		Entry("every earlier row under ?before= alone", "?before=p-2", []string{"p-0", "p-1"}),
		Entry("nothing before the first message", "?before=p-0&limit=2", []string{}),
	)

	DescribeTable("rejects a window it cannot honour with a JSON 400",
		func(ctx SpecContext, query, wantError string) {
			status, _, body := read(ctx, query)
			Expect(status).To(Equal(http.StatusBadRequest), body)
			Expect(sessionErrorText(body)).To(ContainSubstring(wantError))
		},
		Entry("a before cursor no message carries", "?before=p-missing", `no message "p-missing"`),
		Entry("before combined with tail", "?before=p-4&tail=2", "before cannot be combined with tail or offset"),
		Entry("zero page size", "?limit=0", "want a value between 1 and 256"),
		Entry("oversized page", "?limit=257", "want a value between 1 and 256"),
		Entry("zero tail", "?tail=0", "want a value between 1 and 256"),
		Entry("oversized tail", "?tail=257", "want a value between 1 and 256"),
	)

	It("follows only the messages after ?after=, then the state", func(ctx SpecContext) {
		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		response := getSession(streamCtx, server.URL+"/api/captain/sessions/"+pagedID+"?follow=1&after=p-3", "")
		defer response.Body.Close()

		Expect(response.StatusCode).To(Equal(http.StatusOK))
		frames := readSSEFrames(response, 3)
		got := []string{}
		for _, frame := range frames[:2] {
			Expect(frame.event).To(Equal("entry"))
			var message session.Message
			Expect(json.Unmarshal([]byte(frame.data), &message)).To(Succeed())
			got = append(got, message.ID)
		}
		Expect(got).To(Equal([]string{"p-4", "p-5"}))
		Expect(frames[2].event).To(Equal("state"))
	})

	It("refuses an after cursor no message carries before the stream opens", func(ctx SpecContext) {
		response := getSession(ctx, server.URL+"/api/captain/sessions/"+pagedID+"?follow=1&after=p-missing", "")
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		Expect(err).NotTo(HaveOccurred())

		Expect(response.StatusCode).To(Equal(http.StatusBadRequest), string(body))
		Expect(response.Header.Get("Content-Type")).To(ContainSubstring("application/json"))
		Expect(sessionErrorText(string(body))).To(ContainSubstring(`no message "p-missing"`))
	})

	It("answers an unknown session id with 404, not a cursor error", func(ctx SpecContext) {
		response := getSession(ctx, server.URL+"/api/captain/sessions/"+uuid.NewString()+"?follow=1&after=p-3", "")
		defer response.Body.Close()
		Expect(response.StatusCode).To(Equal(http.StatusNotFound))
	})

	It("returns the newest 100 messages by default and reports the complete transcript size", func(ctx SpecContext) {
		const total = 103
		for i := messages; i < total; i++ {
			Expect(captainDBForPaging(ctx).PutChatMessage(ctx, database.PutChatMessageInput{
				SessionID: uuid.MustParse(pagedID), ProviderMessageID: fmt.Sprintf("p-%d", i), Role: "assistant",
				Parts: json.RawMessage(`[{"type":"text","text":"page boundary"}]`),
			})).To(Succeed())
		}
		status, ids, body := read(ctx, "")
		Expect(status).To(Equal(http.StatusOK), body)
		Expect(ids).To(HaveLen(100))
		Expect(ids[0]).To(Equal("p-3"))
		Expect(ids[99]).To(Equal("p-102"))
		var detail session.Session
		Expect(json.Unmarshal([]byte(body), &detail)).To(Succeed())
		Expect(detail.Window).NotTo(BeNil())
		Expect(detail.Window.Messages).To(Equal(total))
	})

	It("resumes via Last-Event-ID and replays an edited older entry after a gap without subscribers", func(ctx SpecContext) {
		base := server.URL + "/api/captain/sessions/" + pagedID
		response := getSession(ctx, base+"?tail=2&checkpoint=1", "application/json")
		Expect(response.StatusCode).To(Equal(http.StatusOK))
		Expect(response.Body.Close()).To(Succeed())
		cursor := response.Header.Get("X-Change-Cursor")
		Expect(cursor).NotTo(BeEmpty())
		const edited = "p-0 edited after snapshot"
		Expect(captainDBForPaging(ctx).PutChatMessage(ctx, database.PutChatMessageInput{
			SessionID: uuid.MustParse(pagedID), ProviderMessageID: "p-0", Role: "assistant", Replace: true,
			Parts: json.RawMessage(fmt.Sprintf(`[{"type":"text","text":%q}]`, edited)),
		})).To(Succeed())
		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		request, err := http.NewRequestWithContext(streamCtx, http.MethodGet, base+"?after=p-102", nil)
		Expect(err).NotTo(HaveOccurred())
		request.Header.Set("Last-Event-ID", cursor)
		request.Header.Set("Accept", "text/event-stream")
		stream, err := server.Client().Do(request)
		Expect(err).NotTo(HaveOccurred())
		defer stream.Body.Close()
		frames := readSSEFrames(stream, 2)
		Expect(frames[0].event).To(Equal("entry"))
		Expect(frames[0].data).To(ContainSubstring(edited))
		Expect(frames[0].id).NotTo(Equal(cursor))
		Expect(frames[1].event).To(Equal("state"))
		Expect(frames[1].id).To(Equal(frames[0].id))
	})
})

func captainDBForPaging(ctx context.Context) *database.DB {
	GinkgoHelper()
	db, err := captainDB(ctx)
	Expect(err).NotTo(HaveOccurred())
	return db
}

// sessionErrorText is the `error` field of a JSON error body.
func sessionErrorText(body string) string {
	GinkgoHelper()
	var decoded struct {
		Error string `json:"error"`
	}
	Expect(json.Unmarshal([]byte(body), &decoded)).To(Succeed(), body)
	return decoded.Error
}
