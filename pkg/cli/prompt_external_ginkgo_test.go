package cli

import (
	"github.com/flanksource/captain/pkg/api"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("PR gate external catalog", func() {
	It("exposes native tool names without changing the server preference key", func() {
		set := api.ToolSet{Definitions: []api.ToolDefinition{{Name: "gavel_history"}}, Catalog: []api.ToolCatalogEntry{{Name: "gavel_history", PreferenceKey: "gavel_history"}}}
		Expect(nativeCatalogNames("gavel", set)).To(Succeed())
		Expect(set.Definitions[0].Name).To(Equal("history"))
		set.Definitions[0].Name = "gavel_git worktree compare"
		Expect(nativeCatalogNames("gavel", set)).To(Succeed())
		Expect(set.Definitions[0].Name).To(Equal("git_worktree_compare"))
		Expect(set.Catalog[0].Name).To(Equal("history"))
		Expect(set.Catalog[0].PreferenceKey).To(Equal("gavel_history"))
	})
})
