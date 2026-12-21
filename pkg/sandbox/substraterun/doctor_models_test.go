package substraterun

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	"github.com/flanksource/captain/pkg/captainconfig"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type doctorTransport func(*http.Request) (*http.Response, error)

func (f doctorTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

var _ = Describe("substrate doctor model access", func() {
	It("fails an unauthorized API key without echoing the response body", func(ctx SpecContext) {
		p := modelProbe{name: "Claude", token: "private-key", transport: doctorTransport(func(r *http.Request) (*http.Response, error) {
			Expect(r.Header.Get("x-api-key")).To(Equal("private-key"))
			Expect(r.Header.Get("Authorization")).To(BeEmpty())
			return &http.Response{StatusCode: 401, Body: io.NopCloser(strings.NewReader("private-key"))}, nil
		})}
		Expect(p.inspect(ctx)).To(Equal([]Check{{Check: "Claude token", Status: "failed", Detail: "HTTP 401 · credential rejected"}}))
	})

	It("distinguishes a missing default from provider models disabled locally", func() {
		p := modelProbe{name: "Codex", defaults: captainconfig.AIDefaults{
			Providers: map[string]captainconfig.ProviderDefaults{"openai": {Model: "missing"}},
			Disabled:  captainconfig.DisabledSelections{Models: []string{"openai/disabled"}},
		}}
		Expect(p.modelRows([]string{"available", "disabled"})).To(Equal([]Check{
			{Check: "Codex default", Status: "warning", Detail: "missing · absent from provider catalog"},
			{Check: "Codex models", Status: "ok", Models: []string{"available"}, Detail: "available"},
			{Check: "Codex disabled locally", Status: "info", Models: []string{"disabled"}, Detail: "disabled"},
		}))
	})

	It("reports the account's visible Codex models and quota without exposing tokens", func(ctx SpecContext) {
		p := modelProbe{name: "Codex", token: "private-value", account: "private-id", version: "0.179.0"}
		p.transport = doctorTransport(func(r *http.Request) (*http.Response, error) {
			Expect(r.Method).To(Equal("GET"))
			Expect(r.Header.Get("Authorization")).To(Equal("Bearer private-value"))
			body := `{"models":[{"slug":"visible","visibility":"list"},{"slug":"internal","visibility":"hide"}]}`
			Expect(r.URL.Host).To(Equal("chatgpt.com"))
			if r.URL.Path == "/backend-api/wham/usage" {
				Expect(r.Header.Get("ChatGPT-Account-ID")).To(Equal("private-id"))
				body = `{"plan_type":"plus","rate_limit":{"primary_window":{"used_percent":25,"limit_window_seconds":18000,"reset_at":1893456000}}}`
			} else {
				Expect(r.URL.RequestURI()).To(Equal("/backend-api/codex/models?client_version=0.179.0"))
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		rows := p.inspect(ctx)
		data, err := json.Marshal(rows)
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(And(ContainSubstring("visible"), ContainSubstring("plus"), ContainSubstring("25% used"), ContainSubstring("5h"), ContainSubstring("2030-01-01")))
		Expect(string(data)).NotTo(Or(ContainSubstring("private-"), ContainSubstring("internal")))
	})

	It("keeps Claude usage when the token lacks model listing permission", func(ctx SpecContext) {
		p := modelProbe{name: "Claude", token: "private-value", oauth: true}
		p.transport = doctorTransport(func(r *http.Request) (*http.Response, error) {
			Expect(r.URL.Host).To(Equal("api.anthropic.com"))
			Expect(r.Header.Get("Authorization")).To(Equal("Bearer private-value"))
			if r.URL.Path == "/api/oauth/usage" {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"seven_day":{"utilization":0,"resets_at":null}}`))}, nil
			}
			return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("private-value"))}, nil
		})
		data, err := json.Marshal(p.inspect(ctx))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(data)).To(And(ContainSubstring("403"), ContainSubstring("0% used"), ContainSubstring("7d")))
		Expect(string(data)).NotTo(ContainSubstring("private-value"))
	})
})
