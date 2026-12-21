package cli

import (
	"context"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

var _ = Describe("Claude setup token", func() {
	It("writes only the OAuth reference into the backend", func() {
		opts := SubstrateConfigureOptions{ClaudeSetupToken: "private/runner"}
		options := map[string]any{"template": "gavel-runner", "envAPI": "env.example:443", "control": "api.example:443"}
		Expect(opts.applyModels(options)).To(Succeed())
		Expect(options["credentials"]).To(Equal([]any{map[string]any{
			"provider": "anthropic", "auth": "oauth-token", "uri": "ate-secret://k8s.io/default/private/runner/CLAUDE_CODE_OAUTH_TOKEN",
		}}))
		opts.AnthropicAPIKeyURI = "ate-secret://example/api/key"
		Expect(opts.applyModels(options)).To(HaveOccurred())
	})

	It("creates and renews a dedicated Secret while protecting unrelated keys", func(ctx SpecContext) {
		secrets := fake.NewClientset().CoreV1().Secrets("private")
		login := func(context.Context) ([]byte, error) { return []byte("first"), nil }
		target := claudeSecret{name: "runner", secrets: secrets}
		Expect(target.setup(ctx, login)).To(Succeed())
		s, err := secrets.Get(ctx, "runner", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Data).To(Equal(map[string][]byte{"CLAUDE_CODE_OAUTH_TOKEN": []byte("first")}))
		s.Data["other"] = []byte("untouched")
		_, err = secrets.Update(ctx, s, metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(target.setup(ctx, func(context.Context) ([]byte, error) { return []byte("next"), nil })).To(Succeed())
		s, err = secrets.Get(ctx, "runner", metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Data).To(Equal(map[string][]byte{"CLAUDE_CODE_OAUTH_TOKEN": []byte("next"), "other": []byte("untouched")}))
		s.Annotations = nil
		_, err = secrets.Update(ctx, s, metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(target.setup(ctx, login)).To(MatchError(ContainSubstring("unmanaged")))
	})
})
