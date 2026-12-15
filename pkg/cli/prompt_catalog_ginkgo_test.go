package cli

import (
	"testing/fstest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("prompt catalog L0", func() {
	It("keeps snapshots stable while replacing, adding and removing host prompts", func(ctx SpecContext) {
		host := fstest.MapFS{"sample.prompt": {Data: []byte("first")}}
		dir := GinkgoT().TempDir()
		scoped := ContextWithPromptSources(ctx, PromptSources{FS: []PromptFS{{Label: "example", FS: host}}})
		load := func() PromptCatalog {
			catalog, err := LoadPromptCatalog(scoped, dir)
			Expect(err).NotTo(HaveOccurred())
			return catalog
		}
		before := load()
		first, err := before.Lookup("sample")
		Expect(err).NotTo(HaveOccurred())
		Expect(first.Content).To(Equal("first"))
		Expect(load().Lookup(first.ID)).To(Equal(first))
		host["sample.prompt"].Data = []byte("other")
		host["nested/sample.prompt"] = &fstest.MapFile{Data: []byte("duplicate")}
		_, err = load().Lookup("sample")
		Expect(err).To(MatchError(ContainSubstring("ambiguous")))
		delete(host, "nested/sample.prompt")
		changed, err := load().Lookup(first.ID)
		Expect(err).NotTo(HaveOccurred())
		Expect(changed.Content).To(Equal("other"))
		Expect(before.Lookup("sample")).To(Equal(first))
		delete(host, "sample.prompt")
		_, err = load().Lookup(first.ID)
		Expect(err).To(MatchError(ContainSubstring("not found")))
	})
})
