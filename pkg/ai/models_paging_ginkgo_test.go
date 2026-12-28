package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("live model listing across pages", func() {
	serve := func(pages map[string]any) *[]string {
		requested := &[]string{}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			*requested = append(*requested, r.URL.RawQuery)
			page, ok := pages[r.URL.RawQuery]
			if !ok {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(page)
		}))
		original := http.DefaultClient.Transport
		http.DefaultClient.Transport = rewriteTransport{base: server.URL, inner: server.Client().Transport}
		DeferCleanup(func() {
			http.DefaultClient.Transport = original
			server.Close()
		})
		return requested
	}
	list := func(p *ModelProvider) ([]string, error) {
		models, err := ListModelsWithAPIKey(context.Background(), p, "example-key")
		ids := make([]string, len(models))
		for i, model := range models {
			ids[i] = model.ID
		}
		return ids, err
	}
	anthropicPage := func(id string, more bool) map[string]any {
		return map[string]any{"data": []any{map[string]any{"id": id}}, "has_more": more, "last_id": id}
	}

	It("follows Anthropic's last_id", func() {
		requested := serve(map[string]any{
			"limit=1000":                   anthropicPage("claude-b", true),
			"after_id=claude-b&limit=1000": anthropicPage("claude-a", false),
		})
		Expect(list(Anthropic)).To(Equal([]string{"claude-a", "claude-b"}))
		Expect(*requested).To(HaveLen(2))
	})

	It("follows Google's nextPageToken", func() {
		serve(map[string]any{
			"pageSize=1000":               map[string]any{"models": []any{map[string]any{"name": "models/gemini-b"}}, "nextPageToken": "two"},
			"pageSize=1000&pageToken=two": map[string]any{"models": []any{map[string]any{"name": "models/gemini-a"}}},
		})
		Expect(list(Google)).To(Equal([]string{"gemini-a", "gemini-b"}))
	})

	It("fails rather than returning part of the list when a later page fails", func() {
		serve(map[string]any{"limit=1000": anthropicPage("claude-b", true)})
		ids, err := list(Anthropic)
		Expect(err).To(MatchError(ModelHTTPError{Provider: "anthropic", StatusCode: http.StatusInternalServerError}))
		Expect(ids).To(BeEmpty())
	})

	It("fails when a listing never ends", func() {
		serve(map[string]any{
			"limit=1000":                   anthropicPage("claude-b", true),
			"after_id=claude-b&limit=1000": anthropicPage("claude-b", true),
		})
		_, err := list(Anthropic)
		Expect(err).To(MatchError(ContainSubstring("repeats page")))
	})

	It("fails when more pages are announced without a marker", func() {
		serve(map[string]any{"limit=1000": map[string]any{"data": []any{}, "has_more": true}})
		_, err := list(Anthropic)
		Expect(err).To(MatchError(ContainSubstring("without a last_id")))
	})
})
