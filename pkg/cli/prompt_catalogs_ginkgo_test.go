package cli

import (
	"context"
	"path/filepath"
	"testing/fstest"

	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/captainconfig"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type requestScopeKey struct{}

var _ = Describe("prompt host catalogs", func() {
	BeforeEach(func() {
		captainconfig.SetPathForTesting(filepath.Join(GinkgoT().TempDir(), "captain.yaml"))
		DeferCleanup(func() { captainconfig.SetPathForTesting("") })
	})

	It("hands a rendered prompt the request's catalogs, listed with that request's values under the run's own context", func() {
		var listedWith any
		catalog := aichat.ToolProviderFunc(func(ctx context.Context) (aichat.ToolSet, error) {
			listedWith = ctx.Value(requestScopeKey{})
			return aichat.ToolSet{}, nil
		})
		files := fstest.MapFS{"ship.prompt": &fstest.MapFile{Data: []byte("---\nmodel: api:sonnet\nmcp:\n  gavel:\n    tools:\n      pr_status: allow\n---\nShip it")}}
		request, cancel := context.WithCancel(context.WithValue(context.Background(), requestScopeKey{}, "ui-session"))
		ctx := ContextWithPromptSources(request, PromptSources{
			FS: []PromptFS{{Label: "catalog-test", FS: files}}, Catalogs: map[string]aichat.ToolProvider{"gavel": catalog},
		})
		detail, err := InspectPrompt(ctx, GinkgoT().TempDir(), "ship")
		Expect(err).NotTo(HaveOccurred())

		rendered, err := renderPrompt(ctx, detail.ID, PromptRenderRequest{})
		Expect(err).NotTo(HaveOccurred())
		cancel()

		Expect(rendered.Input.MCP).To(HaveKey("gavel"))
		Expect(rendered.catalogs).To(HaveKey("gavel"))
		_, err = rendered.catalogs["gavel"].ToolSet(context.Background())
		Expect(err).NotTo(HaveOccurred())
		Expect(listedWith).To(Equal("ui-session"))
		Expect(requiresRunner(rendered.Input)).To(BeTrue(), "only promptrun binds catalog tools")
	})
})
