package state

import (
	"os/exec"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// cmd/captain-hook links this package into every agent hook invocation, so it
// must stay a leaf: no captain, clicky, commons or database packages.
var _ = Describe("dependencies", func() {
	It("imports only the standard library and golang.org/x/sys", func() {
		output, err := exec.Command("go", "list", "-deps", ".").CombinedOutput()
		Expect(err).NotTo(HaveOccurred(), string(output))
		var offenders []string
		for _, pkg := range strings.Fields(string(output)) {
			first := strings.SplitN(pkg, "/", 2)[0]
			isStdlib := !strings.Contains(first, ".")
			if isStdlib || strings.HasPrefix(pkg, "golang.org/x/sys/") || pkg == "github.com/flanksource/captain/pkg/session/state" {
				continue
			}
			offenders = append(offenders, pkg)
		}
		Expect(offenders).To(BeEmpty())
	})
})
