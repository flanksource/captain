package jsonrpc

import (
	"bufio"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestJSONRPC(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "JSON-RPC")
}

var _ = Describe("agent RPC frames", func() {
	DescribeTable("delivers large frames and continues reading", func(ctx SpecContext, omitVersion bool, prefix string) {
		large := strings.Repeat("x", (10<<20)-256)
		stream := strings.NewReader(prefix + `"method":"item","params":"` + large + "\"}\n" + prefix + "\"method\":\"done\"}\n")
		var methods []string
		client := New(io.Discard, stream, omitVersion, Handlers{OnNotification: func(method string, params json.RawMessage) {
			methods = append(methods, method)
			if method == "item" {
				Expect(params).To(HaveLen(len(large) + 2))
			}
		}})
		Expect(client.Run(ctx)).To(Succeed())
		Expect(methods).To(Equal([]string{"item", "done"}))
	}, Entry("Codex", true, "{"), Entry("Claude", false, `{"jsonrpc":"2.0",`))

	It("reports the frame limit to the waiting call", func(ctx SpecContext) {
		requests, w := io.Pipe()
		defer requests.Close()
		defer w.Close()
		c := New(w, strings.NewReader(strings.Repeat("x", (10<<20)+1)), true, Handlers{})
		go func() {
			if bufio.NewScanner(requests).Scan() {
				_ = c.Run(ctx)
			}
		}()
		_, err := c.Call(ctx, "thread/resume", nil)
		Expect(err).To(And(MatchError(ErrClosed), MatchError(bufio.ErrTooLong), MatchError(ContainSubstring("10 MiB"))))
	}, SpecTimeout(10*time.Second))
})
