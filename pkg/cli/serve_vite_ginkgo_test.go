package cli

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing/fstest"

	"github.com/flanksource/deps"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("Vite development proxy", func() {
	It("serves workspace-backed frontend paths through Captain's port", func() {
		vite := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Vite-Request-URI", r.URL.RequestURI())
			w.WriteHeader(http.StatusAccepted)
			_, err := io.WriteString(w, "vite response")
			Expect(err).NotTo(HaveOccurred())
		}))
		DeferCleanup(vite.Close)

		handler, err := newCaptainUIHandler(deps.ServeOptions{
			Dev:     true,
			ViteURL: vite.URL,
		})
		Expect(err).NotTo(HaveOccurred())
		request := httptest.NewRequest(http.MethodGet, "/@vite/client?direct=true", nil)
		response := httptest.NewRecorder()

		handler.ServeHTTP(response, request)

		Expect(response.Code).To(Equal(http.StatusAccepted))
		Expect(response.Header().Get("X-Vite-Request-URI")).To(Equal("/@vite/client?direct=true"))
		Expect(response.Body.String()).To(Equal("vite response"))
	})

	It("rejects a Vite target outside loopback", func() {
		_, err := newCaptainUIHandler(deps.ServeOptions{
			Dev:     true,
			ViteURL: "http://192.0.2.1:5173",
		})

		Expect(err).To(MatchError(ContainSubstring("loopback")))
	})
})

var _ = Describe("embedded Captain frontend", func() {
	DescribeTable("serves pages and assets through the deps handler",
		func(path, accept string, status int, body string) {
			handler, err := newCaptainUIHandler(deps.ServeOptions{Embedded: fstest.MapFS{
				"index.html":    {Data: []byte("<title>Captain</title>")},
				"assets/app.js": {Data: []byte("export {}")},
			}})
			Expect(err).NotTo(HaveOccurred())
			request := httptest.NewRequest(http.MethodGet, path, nil)
			request.Header.Set("Accept", accept)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)

			Expect(response.Code).To(Equal(status))
			Expect(response.Body.String()).To(ContainSubstring(body))
		},
		Entry("entrypoint", "/", "text/html", http.StatusOK, "<title>Captain</title>"),
		Entry("HTML deep link", "/sessions/example", "text/html", http.StatusOK, "<title>Captain</title>"),
		Entry("script", "/assets/app.js", "*/*", http.StatusOK, "export {}"),
		Entry("missing asset", "/assets/missing.js", "text/html", http.StatusNotFound, "404"),
		Entry("non-navigation request", "/sessions/example", "application/json", http.StatusNotFound, "404"),
	)

	It("reports how to build a missing bundle at startup", func() {
		_, err := newCaptainUIHandler(deps.ServeOptions{Embedded: fstest.MapFS{}})

		Expect(err).To(MatchError(ContainSubstring("build with make build")))
	})
})
