package claudeagent

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Claude Agent dependencies", func() {
	var agentDir, sharedDir, npmRan string

	BeforeEach(func() {
		root := GinkgoT().TempDir()
		agentDir, sharedDir, npmRan = filepath.Join(root, "agent"), filepath.Join(root, "shared"), filepath.Join(root, "npm-ran")
		Expect(os.MkdirAll(agentDir, 0o755)).To(Succeed())
		bin := filepath.Join(root, "bin")
		Expect(os.MkdirAll(bin, 0o755)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(bin, "npm"), []byte("#!/bin/sh\n: > '"+npmRan+"'\n"), 0o755)).To(Succeed())
		GinkgoT().Setenv("PATH", bin)
	})

	modules := func(dir string) string { return filepath.Join(dir, "node_modules") }

	It("links a matching shared copy instead of running npm", func() {
		writeInstalledSDK(sharedDir)
		Expect(ensureDependencies(agentDir, sharedDir)).To(Succeed())
		Expect(os.Readlink(modules(agentDir))).To(Equal(modules(sharedDir)))
		Expect(npmRan).NotTo(BeAnExistingFile())
	})

	It("replaces an outdated installation with a matching shared copy", func() {
		writeSDKManifest(agentDir, "0.0.1")
		writeInstalledSDK(sharedDir)
		Expect(ensureDependencies(agentDir, sharedDir)).To(Succeed())
		Expect(os.Readlink(modules(agentDir))).To(Equal(modules(sharedDir)))
		Expect(npmRan).NotTo(BeAnExistingFile())
	})

	It("keeps a matching installation in the agent directory", func() {
		writeInstalledSDK(agentDir)
		writeInstalledSDK(sharedDir)
		Expect(ensureDependencies(agentDir, sharedDir)).To(Succeed())
		info, err := os.Lstat(modules(agentDir))
		Expect(err).NotTo(HaveOccurred())
		Expect(info.IsDir()).To(BeTrue())
	})

	It("lets runs that start together link the shared copy", func() {
		writeInstalledSDK(sharedDir)
		results := make(chan error)
		for range 20 {
			go func() { results <- ensureDependencies(agentDir, sharedDir) }()
		}
		for range 20 {
			Expect(<-results).To(Succeed())
		}
		Expect(os.Readlink(modules(agentDir))).To(Equal(modules(sharedDir)))
		Expect(npmRan).NotTo(BeAnExistingFile())
	})

	It("runs npm when the shared copy is another version", func() {
		writeSDKManifest(sharedDir, "0.0.1")
		Expect(ensureDependencies(agentDir, sharedDir)).To(Succeed())
		Expect(npmRan).To(BeAnExistingFile())
	})
})
