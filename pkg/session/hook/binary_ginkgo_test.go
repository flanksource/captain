package hook

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func mustEvalSymlinks(path string) string {
	resolved, err := filepath.EvalSymlinks(path)
	Expect(err).NotTo(HaveOccurred())
	return resolved
}

var _ = Describe("ResolveBinary", func() {
	var onPath, sibling string

	BeforeEach(func() {
		dir := GinkgoT().TempDir()
		onPath = filepath.Join(dir, Binary)
		Expect(os.WriteFile(onPath, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", dir)

		self, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		sibling = filepath.Join(filepath.Dir(self), Binary)
		DeferCleanup(func() { _ = os.Remove(sibling) })
	})

	It("falls back to PATH when no captain-hook sits next to the running executable", func() {
		Expect(ResolveBinary()).To(Equal(onPath))
	})

	It("prefers the captain-hook next to the running executable over the one on PATH", func() {
		Expect(os.WriteFile(sibling, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		Expect(ResolveBinary()).To(Equal(sibling))
	})

	It("ignores a sibling that is not executable", func() {
		Expect(os.WriteFile(sibling, []byte("not a program"), 0o644)).To(Succeed())
		Expect(ResolveBinary()).To(Equal(onPath))
	})

	It("accepts one found through a relative PATH entry, returning its absolute path", func() {
		project := GinkgoT().TempDir()
		Expect(os.Mkdir(filepath.Join(project, ".bin"), 0o755)).To(Succeed())
		relative := filepath.Join(project, ".bin", Binary)
		Expect(os.WriteFile(relative, []byte("#!/bin/sh\n"), 0o755)).To(Succeed())
		GinkgoT().Chdir(project)
		GinkgoT().Setenv("PATH", ".bin")

		resolved, err := ResolveBinary()

		Expect(err).NotTo(HaveOccurred())
		Expect(filepath.EvalSymlinks(resolved)).To(Equal(mustEvalSymlinks(relative)))
		Expect(filepath.IsAbs(resolved)).To(BeTrue())
	})

	It("fails loudly when neither location has one", func() {
		GinkgoT().Setenv("PATH", GinkgoT().TempDir())
		_, err := ResolveBinary()
		Expect(err).To(MatchError(ErrBinaryNotFound))
	})
})
