package cli

import (
	"github.com/flanksource/captain/pkg/database"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/rpc"
	"github.com/google/uuid"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Session detail availability", func() {
	It("retains identifying metadata without reporting an empty transcript as available", func(ctx SpecContext) {
		id := uuid.New()
		cwd, title := "/work/example", "Session metadata"
		store := &sessionGetOverviewStore{identity: []database.SessionOverview{{
			ID: id, Source: "claude", HostID: "example-host", CWD: &cwd, Title: &title,
			LifecycleStatus: "created", ActivityState: "idle",
		}}}
		result, err := runSessionGet(ctx, store, SessionGetOptions{ID: id.String()})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Sessions).To(HaveLen(1))
		item := result.Sessions[0]
		Expect(item.Detail).NotTo(BeNil())
		Expect(item.Detail.ID).To(Equal(id.String()))
		Expect(item.Detail.CWD).To(Equal(cwd))
		Expect(item.Detail.Title).To(Equal(title))
		Expect(item.DetailAvailable).To(BeFalse())
		Expect(item.Summary.DetailAvailable).To(BeFalse())
		Expect(item.Detail.Messages).To(BeEmpty())
		Expect(item.Pretty().String()).To(ContainSubstring("Transcript: unavailable"))
	})

	It("prefers available content when duplicate resume candidates both retain metadata aggregates", func() {
		metadata := SessionGetItem{
			CaptainID: "metadata", ProviderSessionID: "example-provider-session", Detail: &session.Session{},
		}
		available := SessionGetItem{
			CaptainID: "available", ProviderSessionID: metadata.ProviderSessionID,
			DetailAvailable: true, Detail: &session.Session{Messages: []session.Message{{Role: "assistant"}}},
		}
		selected, err := selectResumeSession([]SessionGetItem{metadata, available})
		Expect(err).NotTo(HaveOccurred())
		Expect(selected).To(Equal(available))
	})

	It("documents unified session fields and availability in the session read response", func() {
		spec := &rpc.OpenAPISpec{Paths: map[string]rpc.OpenAPIPath{}}
		addCaptainSessionReadPaths(spec)
		operation := spec.Paths["/api/v1/sessions/{id}"]["get"]
		variants := operation.Responses["200"].Content["application/json"].Schema.OneOf
		Expect(variants).To(HaveLen(4))
		Expect(variants[2].Properties).To(HaveKey("sessions"))
		Expect(variants[3].Properties).To(HaveKey("messages"))
		Expect(spec.Paths["/api/v1/sessions"]["get"].Responses["200"].Content["application/json"].Schema.OneOf).To(HaveLen(2))
		Expect(spec.Paths).To(HaveKey("/api/v1/sessions/throughput"))
		Expect(variants[1].Properties).To(HaveKey("permissionMode"))
		Expect(variants[1].Properties).To(HaveKey("permissionModes"))
		Expect(variants[1].Properties).NotTo(HaveKey("messages"))
		schema := variants[0]
		Expect(schema.Properties).To(HaveKey("messages"))
		Expect(schema.Properties).To(HaveKey("cwd"))
		Expect(schema.Properties["detailAvailable"].Type).To(Equal("boolean"))
		Expect(schema.Required).To(ContainElements("detailAvailable", "detailSource"))
		Expect(operation.Responses).To(HaveKey("404"))
		var names []string
		for _, parameter := range operation.Parameters {
			names = append(names, parameter.Name)
		}
		Expect(names).To(ConsistOf("id", "view", "tail", "offset", "limit", "before", "after", "cursor", "Last-Event-ID", "X-Change-Checkpoint", "follow"))
	})
})
