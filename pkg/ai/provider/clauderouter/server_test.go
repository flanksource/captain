package clauderouter

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SubQ transport", func() {
	It("isolates concurrent runs and leaves the ordinary environment intact", func(ctx SpecContext) {
		cfg := Config{Model: "savant", ContextWindow: 4000000, APIKey: "private", APIURL: "https://example.invalid/v1"}
		first, err := Start(ctx, cfg)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(first.Close)
		second, err := Start(ctx, cfg)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(second.Close)
		Expect(first.url).NotTo(Equal(second.url))
		Expect(first.route.token).NotTo(Equal(second.route.token))
		base := []string{"ANTHROPIC_API_KEY=old", "CLAUDE_CODE_OAUTH_TOKEN=previous", "SUBQ_API_KEY=private", "PATH=bin"}
		child := first.Environment(base)
		Expect(child).To(ContainElements("PATH=bin", "ANTHROPIC_DEFAULT_HAIKU_MODEL=savant", "CLAUDE_CODE_MAX_CONTEXT_TOKENS=4000000"))
		Expect(child).NotTo(ContainElement(Or(ContainSubstring("private"), ContainSubstring("previous"), ContainSubstring("old"))))
		Expect(base[0]).To(Equal("ANTHROPIC_API_KEY=old"))
	})
	It("converts JSON and preserves cache accounting without exposing reasoning", func() {
		msg, err := response(strings.NewReader(`{"choices":[{"message":{"content":"answer","reasoning":"hidden"},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"prompt_tokens_details":{"cached_tokens":3},"completion_tokens":5}}`), "savant")
		Expect(err).NotTo(HaveOccurred())
		Expect(msg["content"]).To(Equal([]object{{"type": "text", "text": "answer"}}))
		Expect(msg["usage"]).To(Equal(object{"input_tokens": 9, "cache_read_input_tokens": 3, "output_tokens": 5}))
	})
	It("returns upstream throttling with credentials redacted", func() {
		r := router{cfg: Config{APIKey: "private"}}
		w := httptest.NewRecorder()
		r.reply(w, &http.Response{StatusCode: 429, Status: "429", Header: http.Header{"Retry-After": {"2"}}, Body: io.NopCloser(strings.NewReader(`{"error":{"message":"limit for private"}}`))}, true)
		Expect(w.Code).To(Equal(429))
		Expect(w.Header().Get("Retry-After")).To(Equal("2"))
		Expect(w.Body.String()).To(ContainSubstring("rate_limit_error"))
		Expect(w.Body.String()).NotTo(ContainSubstring("private"))
	})
	It("cancels an in-flight completion and closes its listener", func(ctx SpecContext) {
		started, stopped := make(chan struct{}), make(chan struct{})
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			close(started)
			<-r.Context().Done()
			close(stopped)
		}))
		defer upstream.Close()
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		server, err := Start(run, Config{Model: "savant", ContextWindow: 4000000, APIKey: "private", APIURL: upstream.URL})
		Expect(err).NotTo(HaveOccurred())
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, server.url+"/v1/messages", strings.NewReader(`{"messages":[{"role":"user","content":"hello"}]}`))
		Expect(err).NotTo(HaveOccurred())
		req.Header.Set("X-Api-Key", server.route.token)
		done := make(chan error, 1)
		go func() {
			resp, err := http.DefaultClient.Do(req)
			if resp != nil {
				resp.Body.Close()
			}
			done <- err
		}()
		Eventually(started).Should(BeClosed())
		cancel()
		Eventually(stopped).Should(BeClosed())
		Eventually(done).Should(Receive(BeNil()))
		Expect(server.Close()).To(Succeed())
		_, err = http.Get(server.url)
		Expect(err).To(HaveOccurred())
	})
})
