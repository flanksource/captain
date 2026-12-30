package gavel

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/gavel/sdk/agents"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestGavel(t *testing.T) { RegisterFailHandler(Fail); RunSpecs(t, "Gavel provider") }

var _ = Describe("Gavel provider", func() {
	model := api.Model{Name: "claude-sonnet-5-5", Mode: api.ModeAgent}
	It("coalesces the remote stream with usage and cost", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = fmt.Fprint(w, "data: {\"kind\":\"text\",\"text\":\"ready\"}\n\ndata: {\"kind\":\"result\",\"success\":true,\"usage\":{\"inputTokens\":3},\"costUsd\":0.5}\n\n")
		}))
		DeferCleanup(server.Close)
		p, err := New(Config{Model: model, Connect: func(context.Context) (Connection, error) {
			return Connection{Client: agents.Client{URL: server.URL, HTTP: server.Client(), Token: "test"}, MCPToken: "test"}, nil
		}})
		Expect(err).NotTo(HaveOccurred())
		resp, err := p.Execute(context.Background(), api.Spec{Prompt: api.Prompt{User: "hello"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp.Text).To(Equal("ready"))
		Expect(resp.Usage.InputTokens).To(Equal(3))
		Expect(resp.CostUSD).To(Equal(0.5))
	})
	It("rejects unsupported controls before obtaining a connection", func() {
		p, err := New(Config{Model: model, Connect: func(context.Context) (Connection, error) { Fail("unexpected connection"); return Connection{}, nil }})
		Expect(err).NotTo(HaveOccurred())
		temp := 0.5
		for _, m := range []api.Model{{Effort: "high"}, {Temperature: &temp}, {Fallbacks: []api.Model{model}}} {
			_, err = p.ExecuteStream(context.Background(), api.Spec{Model: m})
			Expect(err).To(HaveOccurred())
		}
	})
	It("preserves tool lineage and rejects invalid usage", func() {
		e := agents.Event{Kind: agents.EventToolUse, Tool: "report", ToolCallID: "call", ParentToolCallID: "parent"}
		Expect(convert(e)).To(Equal(api.Event{Kind: api.EventToolUse, Tool: "report", ToolCallID: "call", ParentToolCallID: "parent"}))
		e.Usage = []byte(`{"inputTokens":"wrong"}`)
		Expect(convert(e).Kind).To(Equal(api.EventError))
	})
	It("keeps disabled runtimes unavailable and removes local capability claims", func() {
		rows := Models(api.Available())
		Expect(rows).NotTo(BeEmpty())
		for _, row := range rows {
			Expect(row.Temperature || row.Reasoning).To(BeFalse())
			Expect(row.InputMediaTypes).To(BeEmpty())
		}
		families := api.RuntimeCatalog()
		for i := range families {
			for j := range families[i].Modes {
				families[i].Modes[j].Disabled = true
			}
		}
		Expect(Runtimes(nil, families, rows)).To(BeEmpty())
	})
})
