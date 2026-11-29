package hook

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ParseCommand", func() {
	const binary = "/Users/a b/go/bin/captain-hook"
	notify := ClaudeHooks[0]

	DescribeTable("reads back what Command renders",
		func(url string, want CommandLine) {
			got, ok := ParseCommand(notify.Command(binary, url))
			Expect(ok).To(BeTrue())
			Expect(got).To(Equal(want))
		},
		Entry("without a pinned serve URL", "", CommandLine{Binary: binary, Args: notify.Args}),
		Entry("with a pinned serve URL", "http://localhost:9021", CommandLine{Binary: binary, Args: notify.Args, URL: "http://localhost:9021"}),
		Entry("with a quote in the URL", "http://h/it's", CommandLine{Binary: binary, Args: notify.Args, URL: "http://h/it's"}),
	)

	It("rejects a command that is not captain-hook's", func() {
		_, ok := ParseCommand("/usr/local/bin/captain hook monitor notify --provider claude")
		Expect(ok).To(BeFalse())
		_, ok = ParseCommand("say done")
		Expect(ok).To(BeFalse())
	})

	It("rejects an unterminated quote", func() {
		_, ok := ParseCommand("'/bin/captain-hook claude notify")
		Expect(ok).To(BeFalse())
	})
})
