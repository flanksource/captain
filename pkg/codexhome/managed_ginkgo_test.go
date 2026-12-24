package codexhome

import (
	"os"
	"path/filepath"
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("managed Codex homes", func() {
	BeforeEach(func() {
		root := GinkgoT().TempDir()
		GinkgoT().Setenv("XDG_CONFIG_HOME", root)
		GinkgoT().Setenv("CODEX_HOME", filepath.Join(root, "user"))
		GinkgoT().Setenv("CODEX_SQLITE_HOME", "")
	})

	It("publishes identical homes concurrently and discovers only private rollouts", func() {
		const workers = 8
		var homes [workers]Home
		var errs [workers]error
		var wg sync.WaitGroup
		for i := range workers {
			wg.Go(func() {
				homes[i], errs[i] = Prepare(Request{Denies: [][]string{{"git", "push"}}})
			})
		}
		wg.Wait()
		for i := range workers {
			Expect(errs[i]).NotTo(HaveOccurred())
			Expect(homes[i]).To(Equal(homes[0]))
		}
		private, err := Prepare(Request{Options: Options{ReadOnly: true}})
		Expect(err).NotTo(HaveOccurred())
		sessions := filepath.Join(private.Path, "sessions")
		Expect(os.Mkdir(sessions, 0700)).To(Succeed())
		roots, err := SessionRoots()
		Expect(err).NotTo(HaveOccurred())
		Expect(roots).To(ContainElement(sessions))
		Expect(roots).NotTo(ContainElement(filepath.Join(homes[0].Path, "sessions")))
	})

	It("keeps isolated state intact when the same options recur", func() {
		request := Request{Options: Options{SkipMemory: true}}
		home, err := Prepare(request)
		Expect(err).NotTo(HaveOccurred())
		state := filepath.Join(home.SQLite, "state_5.sqlite")
		Expect(os.WriteFile(state, []byte("existing"), 0600)).To(Succeed())
		request.SkipHooks = true
		other, err := Prepare(request)
		Expect(err).NotTo(HaveOccurred())
		Expect(other.Path).NotTo(Equal(home.Path))
		request.SkipHooks = false
		Expect(Prepare(request)).To(Equal(home))
		Expect(os.ReadFile(state)).To(Equal([]byte("existing")))
	})
})
