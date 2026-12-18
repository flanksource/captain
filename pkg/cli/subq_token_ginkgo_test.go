package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/ai"
	"github.com/flanksource/captain/pkg/credentials"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("SubQ token vault", func() {
	It("validates before saving and uses the vault for CLI execution, Whoami and current-token tests", func(ctx SpecContext) {
		credentials.SetPathForTesting(filepath.Join(GinkgoT().TempDir(), "vault"))
		DeferCleanup(credentials.SetPathForTesting, "")
		GinkgoT().Setenv("SUBQ_API_KEY", "other-value")
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") == "Bearer snap-only" {
				fmt.Fprint(w, `{"data":[{"id":"subq-snap-1.3"}]}`)
				return
			}
			if r.Method != "GET" || r.URL.Path != "/v1/models" || r.Header.Get("Authorization") != "Bearer example-value" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"data":[{"id":"subq-savant-1.4"}]}`)
		}))
		defer upstream.Close()
		previous := configureTokenModels
		DeferCleanup(func() { configureTokenModels = previous })
		configureTokenModels = func(ctx context.Context, p *ai.ModelProvider, key string) ([]ai.ModelDef, error) {
			return ai.ListModelsWithAPIKeyAndURL(ctx, p, key, upstream.URL)
		}
		mux := http.NewServeMux()
		registerProviderTokenHandlers(mux)
		put := func(key string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPut, "http://localhost/api/captain/ai/providers/subq/token", strings.NewReader(`{"token":"`+key+`"}`))
			req.RemoteAddr = "127.0.0.1:1234"
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			return w
		}
		w := put("example-value")
		Expect(w.Code).To(Equal(200), w.Body.String())
		Expect(w.Body.String()).NotTo(ContainSubstring("example-value"))
		Expect(put("rejected").Code).To(Equal(422))
		Expect(put("snap-only").Body.String()).To(ContainSubstring("no access to Savant"))
		Expect(providerParameter(true).Schema.Enum).To(ContainElement("subq"))
		resolved, err := ai.ResolveAPIKey(ai.SubQ, ai.ModeCLI)
		Expect(err).NotTo(HaveOccurred())
		Expect(resolved.Token).To(Equal("example-value"))
		status, err := ai.ProbeAdapters(ai.WhoamiOptions{Provider: "subq"}, ai.OSAuthProbe())
		Expect(err).NotTo(HaveOccurred())
		Expect(status).To(HaveLen(1))
		Expect(status[0].AuthMethod).To(Equal("Captain vault"))
		result, err := runProviderTokenConfigure(ctx, ai.SubQ, ConfigureOptions{Test: true})
		Expect(err).NotTo(HaveOccurred())
		Expect(result.Source).To(Equal(credentials.SourceVault))
	})
})
