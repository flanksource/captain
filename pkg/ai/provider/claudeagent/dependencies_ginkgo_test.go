package claudeagent

import (
	"errors"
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

	It("keeps the shared copy linked for every run that starts together", func() {
		writeInstalledSDK(sharedDir)
		for range 50 {
			Expect(os.RemoveAll(modules(agentDir))).To(Succeed())
			writeSDKManifest(agentDir, "0.0.1")
			results := make(chan error)
			for range 20 {
				go func() {
					err := ensureDependencies(agentDir, sharedDir)
					if err == nil {
						_, err = os.Stat(modules(agentDir))
					}
					results <- err
				}()
			}
			var errs []error
			for range 20 {
				errs = append(errs, <-results)
			}
			Expect(errors.Join(errs...)).NotTo(HaveOccurred())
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
