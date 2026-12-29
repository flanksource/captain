package aichat

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"io"
	"os"
	"testing"
	"time"
)

func TestMCPStderrHelper(t *testing.T) {
	if os.Getenv("CAPTAIN_MCP_STDERR_HELPER") != "1" {
		return
	}
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stderr.WriteString("completed after EOF\n"); err != nil {
		t.Fatal(err)
	}
}

var _ = Describe("MCP stdio shutdown", func() {
	It("drains final diagnostics until the server exits", func(ctx SpecContext) {
		ch, err := mcpTransport(ctx, MCPServer{Command: os.Args[0], Args: []string{"-test.run=^TestMCPStderrHelper$"}, Env: []string{"CAPTAIN_MCP_STDERR_HELPER=1"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(ch.Start(ctx)).To(Succeed())
		Expect(ch.Close()).To(Succeed())
	}, SpecTimeout(10*time.Second))
})
