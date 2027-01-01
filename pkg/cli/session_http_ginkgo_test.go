package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/claude"
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	sessionquery "github.com/flanksource/captain/pkg/session/query"
	"github.com/flanksource/commons-db/dbtest"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	segmentjson "github.com/segmentio/encoding/json"
)

var _ = Describe("SessionHandler", Ordered, func() {
	const planMarkdown = "# Plan: shadow activities by age"
	var (
		db       *database.DB
		planned  *database.Session
		followed *database.Session
		server   *httptest.Server
	)

	BeforeAll(func(ctx SpecContext) {
		handle := dbtest.ForGinkgo(dbtest.Options{Name: "captain_session_handler"})
		var err error
		db, err = database.Open(ctx, database.WithDSN(handle.DSN()), database.WithMigrations())
		Expect(err).NotTo(HaveOccurred())
		setCaptainDBForTest(db)
		DeferCleanup(func() {
			setCaptainDBForTest(nil)
			Expect(db.Close()).To(Succeed())
		})

		home, err := os.MkdirTemp("", "captain-session-handler-home-")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() { Expect(os.RemoveAll(home)).To(Succeed()) })
		previousHome := os.Getenv("HOME")
		Expect(os.Setenv("HOME", home)).To(Succeed())
		DeferCleanup(func() { Expect(os.Setenv("HOME", previousHome)).To(Succeed()) })

		providerID := uuid.NewString()
		cwd := filepath.Join(home, "work")
		historyPath := writeExitPlanTranscript(cwd, providerID, planMarkdown)
		planned, err = db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: providerID, Source: "claude", Provider: "anthropic",
			HostID: captainHostID(), CWD: cwd, Path: historyPath,
		})
		Expect(err).NotTo(HaveOccurred())

		followed, err = db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: uuid.NewString(), Source: "claude", Provider: "anthropic", HostID: captainHostID(),
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(db.PutChatMessage(ctx, database.PutChatMessageInput{
			SessionID: followed.ID, ProviderMessageID: "streamed-1", Role: "assistant",
			Parts: json.RawMessage(`[{"type":"text","text":"streamed over SSE"}]`),
		})).To(Succeed())

		// Mounted exactly as a host (captain serve, gavel) mounts it.
		mux := http.NewServeMux()
		mux.Handle("/api/v1/sessions/", http.StripPrefix("/api/v1/sessions", SessionHandler()))
		server = httptest.NewServer(mux)
		DeferCleanup(server.Close)
	})

	It("returns the unified session with the plan the transcript's ExitPlanMode carried", func(ctx SpecContext) {
		response := getSession(ctx, server.URL+"/api/v1/sessions/"+planned.ID.String(), "application/json")
		defer response.Body.Close()

		Expect(response.StatusCode).To(Equal(http.StatusOK))
		Expect(response.Header.Get("Content-Type")).To(HavePrefix("application/json"))
		var body sessionReadResponse
		Expect(json.NewDecoder(response.Body).Decode(&body)).To(Succeed())
		Expect(body.ID).To(Equal(planned.ID.String()))
		Expect(body.DetailAvailable).To(BeTrue())
		Expect(body.DetailSource["messages"]).To(Equal("transcript"))
		Expect(body.Plan).NotTo(BeNil())
		Expect(body.Plan.Content).To(Equal(planMarkdown))
		Expect(body.PermissionModes).To(Equal(api.SupportedPermissionModes(api.Anthropic, resumeMode)))
	})

	It("returns only identity and permissions for a resume read", func(ctx SpecContext) {
		base := server.URL + "/api/v1/sessions/" + planned.ID.String()
		response := getSession(ctx, base+"?view=resume", "application/json")
		defer response.Body.Close()
		Expect(response.StatusCode).To(Equal(http.StatusOK))
		var fields map[string]json.RawMessage
		Expect(json.NewDecoder(response.Body).Decode(&fields)).To(Succeed())
		Expect(fields).To(HaveKey("id"))
		Expect(fields["id"]).To(MatchJSON(strconv.Quote(planned.ID.String())))
		var modes []api.PermissionMode
		Expect(json.Unmarshal(fields["permissionModes"], &modes)).To(Succeed())
		Expect(modes).To(Equal(api.SupportedPermissionModes(api.Anthropic, resumeMode)))
		Expect(fields["view"]).To(MatchJSON(`"resume"`))
		delete(fields, "permissionMode")
		Expect(fields).To(HaveLen(3))

		for _, query := range []string{"?view=unknown", "?view=resume&tail=1", "?view=resume&follow=1"} {
			invalid := getSession(ctx, base+query, "application/json")
			invalid.Body.Close()
			Expect(invalid.StatusCode).To(Equal(http.StatusBadRequest), query)
		}
	})

	It("reports an unknown session as a JSON 404", func(ctx SpecContext) {
		response := getSession(ctx, server.URL+"/api/v1/sessions/"+uuid.NewString(), "application/json")
		defer response.Body.Close()

		Expect(response.StatusCode).To(Equal(http.StatusNotFound))
		var body map[string]any
		Expect(json.NewDecoder(response.Body).Decode(&body)).To(Succeed())
		Expect(body["error"]).To(ContainSubstring("not found"))
	})

	It("returns the same canonical session for its provider, owner, and transcript IDs", func(ctx SpecContext) {
		providerID := uuid.NewString()
		owner, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: providerID, Source: "captain", Provider: "anthropic", HostID: captainHostID(),
		})
		Expect(err).NotTo(HaveOccurred())
		transcript, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: providerID, Source: "claude", Provider: "anthropic", HostID: captainHostID(),
			ParentSessionID: &owner.ID, ParentRelation: database.SessionParentRelationTranscript,
		})
		Expect(err).NotTo(HaveOccurred())
		const message = "A follow-up in the execution transcript"
		Expect(db.PutChatMessage(ctx, database.PutChatMessageInput{
			SessionID: transcript.ID, ProviderMessageID: uuid.NewString(), Role: "user",
			Parts: json.RawMessage(`[{"type":"text","text":"` + message + `"}]`),
		})).To(Succeed())

		for _, identity := range []string{owner.ID.String(), transcript.ID.String(), providerID} {
			response := getSession(ctx, server.URL+"/api/v1/sessions/"+identity+"?tail=1", "application/json")
			defer response.Body.Close()
			Expect(response.StatusCode).To(Equal(http.StatusOK), identity)
			var body sessionReadResponse
			Expect(json.NewDecoder(response.Body).Decode(&body)).To(Succeed())
			Expect(body.ID).To(Equal(owner.ID.String()), identity)
			resume := getSession(ctx, server.URL+"/api/v1/sessions/"+identity+"?view=resume", "application/json")
			defer resume.Body.Close()
			Expect(resume.StatusCode).To(Equal(http.StatusOK))
			var metadata sessionResumeResponse
			Expect(json.NewDecoder(resume.Body).Decode(&metadata)).To(Succeed())
			Expect(metadata).To(Equal(sessionResumeResponse{
				View: "resume", ID: body.ID, PermissionMode: body.PermissionMode, PermissionModes: body.PermissionModes,
			}))
			Expect(body.Messages).To(ConsistOf(HaveField("Parts", ConsistOf(HaveField("Text", message)))))
		}
	})

	It("returns one session for a run whose log the monitor filed under another host name", func(ctx SpecContext) {
		providerID := uuid.NewString()
		logged, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: providerID, Source: "claude", HostID: "name-before-dhcp",
		})
		Expect(err).NotTo(HaveOccurred())
		owner, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: providerID, Source: "captain", Provider: "anthropic", HostID: captainHostID(),
		})
		Expect(err).NotTo(HaveOccurred())
		_, err = db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: providerID, Source: "claude", Provider: "anthropic", HostID: captainHostID(),
			ParentSessionID: &owner.ID, ParentRelation: database.SessionParentRelationTranscript,
		})
		Expect(err).NotTo(HaveOccurred())

		for _, identity := range []string{providerID, logged.ID.String(), owner.ID.String()} {
			response := getSession(ctx, server.URL+"/api/v1/sessions/"+identity+"?tail=20", "application/json")
			defer response.Body.Close()
			Expect(response.StatusCode).To(Equal(http.StatusOK), identity)
			var body sessionReadResponse
			Expect(json.NewDecoder(response.Body).Decode(&body)).To(Succeed())
			Expect(body.ID).To(Equal(owner.ID.String()), identity)
		}
	})

	It("reports a provider ID shared by unrelated sessions as a JSON 409", func(ctx SpecContext) {
		providerID := uuid.NewString()
		for _, source := range []string{"claude", "codex"} {
			_, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
				ProviderSessionID: providerID, Source: source, HostID: captainHostID(),
			})
			Expect(err).NotTo(HaveOccurred())
		}

		response := getSession(ctx, server.URL+"/api/v1/sessions/"+providerID, "application/json")
		defer response.Body.Close()
		Expect(response.StatusCode).To(Equal(http.StatusConflict))
		var body map[string]string
		Expect(json.NewDecoder(response.Body).Decode(&body)).To(Succeed())
		Expect(body["error"]).To(ContainSubstring("ambiguous"))
	})

	It("preserves estimated tool usage and cache cost in the session JSON", func(ctx SpecContext) {
		stored, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: uuid.NewString(), Source: "codex", Provider: "openai", HostID: captainHostID(),
		})
		Expect(err).NotTo(HaveOccurred())
		estimate := &session.ToolCostEstimate{SharedCalls: 2, Cost: api.Cost{
			InputTokens: 100, OutputTokens: 20, CacheReadTokens: 800,
			InputCost: 0.0002, OutputCost: 0.0002, CacheReadCost: 0.00008,
		}}
		parts, err := json.Marshal([]session.Part{{
			Type: "dynamic-tool", ToolName: "Bash", ToolCallID: "estimated-shell",
			State: "output-available", Input: segmentjson.RawMessage(`{"command":"pwd"}`), EstimatedCost: estimate,
		}})
		Expect(err).NotTo(HaveOccurred())
		Expect(db.PutChatMessage(ctx, database.PutChatMessageInput{
			SessionID: stored.ID, ProviderMessageID: "estimated-message", Role: "assistant", Parts: parts,
		})).To(Succeed())
		response := getSession(ctx, server.URL+"/api/v1/sessions/"+stored.ID.String(), "application/json")
		defer response.Body.Close()
		Expect(response.StatusCode).To(Equal(http.StatusOK))
		var body session.Session
		Expect(json.NewDecoder(response.Body).Decode(&body)).To(Succeed())
		Expect(body.Messages).To(HaveLen(1))
		Expect(body.Messages[0].Parts[0].EstimatedCost).To(Equal(estimate))
	})

	It("returns metadata and unavailable detail sources for an existing empty session", func(ctx SpecContext) {
		empty, err := db.CreateOrGetSession(ctx, database.CreateSessionInput{
			ProviderSessionID: uuid.NewString(), Source: "claude", Provider: "anthropic", HostID: captainHostID(),
		})
		Expect(err).NotTo(HaveOccurred())

		response := getSession(ctx, server.URL+"/api/v1/sessions/"+empty.ID.String(), "application/json")
		defer response.Body.Close()

		Expect(response.StatusCode).To(Equal(http.StatusOK))
		var body map[string]any
		Expect(json.NewDecoder(response.Body).Decode(&body)).To(Succeed())
		Expect(body).To(HaveKeyWithValue("id", empty.ID.String()))
		Expect(body).To(HaveKeyWithValue("source", "claude"))
		Expect(body).To(HaveKeyWithValue("lifecycleStatus", "created"))
		Expect(body).To(HaveKeyWithValue("detailAvailable", false))
		Expect(body["detailSource"]).To(Equal(map[string]any{
			"messages": "none", "prompt": "none", "turns": "none", "usage": "none", "approvals": "none",
		}))
		Expect(body).NotTo(HaveKey("error"))
	})

	It("streams entry and state frames with ?follow=1", func(ctx SpecContext) {
		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		response := getSession(streamCtx, server.URL+"/api/v1/sessions/"+followed.ID.String()+"?follow=1", "")
		defer response.Body.Close()

		Expect(response.StatusCode).To(Equal(http.StatusOK))
		Expect(response.Header.Get("Content-Type")).To(Equal("text/event-stream"))
		frames := readSSEFrames(response, 2)
		Expect(frames[0].event).To(Equal("entry"))
		var message session.Message
		Expect(json.Unmarshal([]byte(frames[0].data), &message)).To(Succeed())
		Expect(message.ID).To(Equal("streamed-1"))
		Expect(message.Parts[0].Text).To(Equal("streamed over SSE"))
		Expect(frames[1].event).To(Equal("state"))
		var state sessionquery.FollowState
		Expect(json.Unmarshal([]byte(frames[1].data), &state)).To(Succeed())
		Expect(state.Facets).To(MatchRegexp(`^[0-9a-f]{16}$`))
		state.Facets = ""
		Expect(state).To(Equal(sessionquery.FollowState{Revision: 0, LifecycleStatus: "created", ActivityState: "idle"}))
	})

	It("reports a rejected follow to an EventSource as an SSE error frame", func(ctx SpecContext) {
		const unknownCursor = "never-emitted"
		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		// Every browser EventSource request carries this Accept header.
		response := getSession(streamCtx, server.URL+"/api/v1/sessions/"+followed.ID.String()+"?follow=1&after="+unknownCursor, "text/event-stream")
		defer response.Body.Close()

		Expect(response.StatusCode).To(Equal(http.StatusOK))
		Expect(response.Header.Get("Content-Type")).To(Equal("text/event-stream"))
		frames := readSSEFrames(response, 1)
		Expect(frames[0].event).To(Equal("error"))
		var reported map[string]string
		Expect(json.Unmarshal([]byte(frames[0].data), &reported)).To(Succeed())
		Expect(reported["error"]).To(ContainSubstring(`no message "` + unknownCursor + `" in the session`))
	})

	It("streams with Accept: text/event-stream", func(ctx SpecContext) {
		streamCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		response := getSession(streamCtx, server.URL+"/api/v1/sessions/"+followed.ID.String(), "text/event-stream")
		defer response.Body.Close()

		Expect(response.Header.Get("Content-Type")).To(Equal("text/event-stream"))
		Expect(readSSEFrames(response, 1)[0].event).To(Equal("entry"))
	})

	DescribeTable("serves POST /{id}/message through the mounted handler",
		func(ctx SpecContext, body, wantMessage string) {
			response := postSessionMessage(ctx, server.URL+"/api/v1/sessions/"+followed.ID.String()+"/message", body)
			defer response.Body.Close()

			// A 400 naming the request defect proves handleSessionMessage ran: an
			// unrouted POST would be a 404 or 405 from the mux.
			Expect(response.StatusCode).To(Equal(http.StatusBadRequest))
			text, err := io.ReadAll(response.Body)
			Expect(err).NotTo(HaveOccurred())
			Expect(string(text)).To(ContainSubstring(wantMessage))
		},
		Entry("refusing an unknown request field", `{"unknownField":true}`, "invalid request"),
		Entry("refusing empty text for a session with no live chat", `{"text":"  "}`, "message text is required"),
	)
})

func postSessionMessage(ctx context.Context, url, body string) *http.Response {
	GinkgoHelper()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(body))
	Expect(err).NotTo(HaveOccurred())
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	Expect(err).NotTo(HaveOccurred())
	return response
}

func getSession(ctx context.Context, url, accept string) *http.Response {
	GinkgoHelper()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	Expect(err).NotTo(HaveOccurred())
	if accept != "" {
		request.Header.Set("Accept", accept)
	}
	response, err := http.DefaultClient.Do(request)
	Expect(err).NotTo(HaveOccurred())
	return response
}

type sseFrame struct{ id, event, data string }

// readSSEFrames reads the first n event frames, skipping keep-alive comments.
func readSSEFrames(response *http.Response, n int) []sseFrame {
	GinkgoHelper()
	frames := make(chan sseFrame)
	go func() {
		defer GinkgoRecover()
		defer close(frames)
		scanner := bufio.NewScanner(response.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		var current sseFrame
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "id: "):
				current.id = strings.TrimPrefix(line, "id: ")
			case strings.HasPrefix(line, "event: "):
				current.event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				current.data = strings.TrimPrefix(line, "data: ")
			case line == "" && current.event != "":
				frames <- current
				current = sseFrame{}
			}
		}
	}()
	var collected []sseFrame
	timeout := time.After(10 * time.Second)
	for len(collected) < n {
		select {
		case frame, open := <-frames:
			Expect(open).To(BeTrue(), "stream ended after %d frames", len(collected))
			collected = append(collected, frame)
		case <-timeout:
			Fail("timed out waiting for SSE frames")
		}
	}
	return collected
}

// writeExitPlanTranscript writes a one-entry Claude log whose ExitPlanMode call
// carries the plan, where transcript discovery looks for it under $HOME.
func writeExitPlanTranscript(cwd, providerID, planMarkdown string) string {
	GinkgoHelper()
	historyPath := filepath.Join(claude.GetProjectsDir(), claude.NormalizePath(cwd), providerID+".jsonl")
	entry, err := json.Marshal(map[string]any{
		"type": "assistant", "sessionId": providerID, "uuid": "assistant-plan",
		"timestamp": "2026-09-24T10:00:00Z", "cwd": cwd, "slug": "shadow-activities",
		"message": map[string]any{"role": "assistant", "content": []any{
			map[string]any{"type": "tool_use", "id": "tool-plan", "name": "ExitPlanMode",
				"input": map[string]any{"planFilePath": filepath.Join(cwd, "plan.md"), "plan": planMarkdown}},
		}},
	})
	Expect(err).NotTo(HaveOccurred())
	Expect(os.MkdirAll(filepath.Dir(historyPath), 0o755)).To(Succeed())
	Expect(os.WriteFile(historyPath, append(entry, '\n'), 0o644)).To(Succeed())
	return historyPath
}
