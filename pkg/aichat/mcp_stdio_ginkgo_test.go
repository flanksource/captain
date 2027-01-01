package aichat

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestMCPStderrHelper(t *testing.T) {
	if os.Getenv("CAPTAIN_MCP_STDERR_HELPER") != "1" {
		return
	}
	if os.Getenv("WAIT_FOR_TERM") == "1" {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
		defer stop()
		<-ctx.Done()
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
	It("accepts a clean exit after the EOF grace period", func(ctx SpecContext) {
		ch, err := startMCPProcess(ctx, MCPServer{Command: os.Args[0], Args: []string{"-test.run=^TestMCPStderrHelper$"},
			Env: []string{"CAPTAIN_MCP_STDERR_HELPER=1", "WAIT_FOR_TERM=1"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(ch.Start(ctx)).To(Succeed())
		Expect(ch.Close()).To(Succeed())
	}, SpecTimeout(10*time.Second))

	It("times out initialization when a server never replies", func(ctx SpecContext) {
		server := MCPServer{Name: "silent", Command: os.Args[0], Args: []string{"-test.run=^TestMCPStderrHelper$"},
			Env: []string{"CAPTAIN_MCP_STDERR_HELPER=1"}, DiscoveryTimeout: 100 * time.Millisecond}
		parent, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, err := dialMCPServer(parent, server)
		Expect(err).To(MatchError(context.DeadlineExceeded))
		Expect(parent.Err()).NotTo(HaveOccurred())
	}, SpecTimeout(10*time.Second))

	It("drains final diagnostics until the server exits", func(ctx SpecContext) {
		ch, err := mcpTransport(ctx, MCPServer{Command: os.Args[0], Args: []string{"-test.run=^TestMCPStderrHelper$"}, Env: []string{"CAPTAIN_MCP_STDERR_HELPER=1"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(ch.Start(ctx)).To(Succeed())
		Expect(ch.Close()).To(Succeed())
	}, SpecTimeout(10*time.Second))
})
