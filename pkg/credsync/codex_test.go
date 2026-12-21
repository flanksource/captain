package credsync_test

import (
	"bytes"
	"context"

	"github.com/flanksource/captain/pkg/credsync"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

var _ = Describe("Secret-managed Codex sessions", func() {
	const original = `{"auth_mode":"chatgpt","tokens":{"account_id":"alice","access_token":"first","refresh_token":"previous","id_token":"id"}}`
	const rotated = `{"auth_mode":"chatgpt","tokens":{"account_id":"alice","access_token":"second","refresh_token":"next","id_token":"updated"},"last_refresh":"2026-11-01T00:00:00Z"}`
	var auth credsync.CodexAuth
	const marker = "captain.flanksource.com/write-back"
	BeforeEach(func() {
		client := fake.NewClientset(&v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "session", Namespace: "private", Annotations: map[string]string{marker: "auth.json", "keep": "yes"}}, Data: map[string][]byte{"auth.json": []byte(original), "other": []byte("keep")}})
		auth = credsync.CodexAuth{Secrets: client.CoreV1().Secrets("private"), Name: "session"}
	})
	read := func(ctx context.Context) *v1.Secret {
		secret, err := auth.Secrets.Get(ctx, auth.Name, metav1.GetOptions{})
		Expect(err).NotTo(HaveOccurred())
		return secret
	}
	It("creates a marked Secret and renews the same login", func(ctx SpecContext) {
		auth.Name = "fresh"
		Expect(auth.SaveLogin(ctx, []byte(original))).To(Succeed())
		Expect(read(ctx).Annotations).To(Equal(map[string]string{marker: "auth.json"}))
		Expect(auth.SaveLogin(ctx, []byte(rotated))).To(Succeed())
		Expect(read(ctx).Data["auth.json"]).To(Equal([]byte(rotated)))
		account, access, err := auth.Inspect(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(account).To(Equal("alice"))
		Expect(access).To(Equal("second"))
	})
	It("only renews a matching, idle login and preserves unrelated fields", func(ctx SpecContext) {
		Expect(auth.SaveLogin(ctx, bytes.ReplaceAll([]byte(original), []byte("alice"), []byte("bob")))).To(HaveOccurred())
		session, err := auth.Acquire(ctx, "busy")
		Expect(err).NotTo(HaveOccurred())
		Expect(auth.SaveLogin(ctx, []byte(rotated))).To(MatchError(ContainSubstring("in use")))
		Expect(session.Finish(ctx, nil)).To(Succeed())
		Expect(read(ctx).Data["auth.json"]).To(Equal([]byte(original)))
		Expect(auth.SaveLogin(ctx, []byte(rotated))).To(Succeed())
		Expect(read(ctx).Data["other"]).To(Equal([]byte("keep")))
		Expect(read(ctx).Annotations["keep"]).To(Equal("yes"))
	})
	It("requires setup before use and respects revocation during a run", func(ctx SpecContext) {
		s, err := auth.Acquire(ctx, "one")
		Expect(err).NotTo(HaveOccurred())
		secret := read(ctx)
		delete(secret.Annotations, marker)
		_, err = auth.Secrets.Update(ctx, secret, metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Finish(ctx, []byte(rotated))).To(MatchError(ContainSubstring(marker)))
		Expect(read(ctx).Data["auth.json"]).To(Equal([]byte(original)))
		Expect(read(ctx).Annotations).To(Equal(map[string]string{"keep": "yes"}))
		_, _, err = auth.Inspect(ctx)
		Expect(err).To(MatchError(ContainSubstring(marker)))
		_, err = auth.Acquire(ctx, "two")
		Expect(err).To(MatchError(ContainSubstring(marker)))
		Expect(auth.EnableWriteBack(ctx)).To(Succeed())
		Expect(read(ctx).Annotations).To(Equal(map[string]string{marker: "auth.json", "keep": "yes"}))
		Expect(auth.EnableWriteBack(ctx)).To(Succeed())
	})
	It("serializes refresh and restores the complete rotated file on the next run", func(ctx SpecContext) {
		s, err := auth.Acquire(ctx, "one")
		Expect(err).NotTo(HaveOccurred())
		Expect(s.File).To(Equal([]byte(original)))
		_, err = auth.Acquire(ctx, "two")
		Expect(err).To(MatchError(ContainSubstring("in use")))
		Expect(s.Finish(ctx, []byte(rotated))).To(Succeed())
		Expect(read(ctx).Data["other"]).To(Equal([]byte("keep")))
		Expect(read(ctx).Annotations).To(Equal(map[string]string{marker: "auth.json", "keep": "yes"}))
		next, err := auth.Acquire(ctx, "two")
		Expect(err).NotTo(HaveOccurred())
		Expect(next.File).To(Equal([]byte(rotated)))
		Expect(next.Finish(ctx, next.File)).To(Succeed())
	})
	It("preserves a newer Secret if another writer intervenes", func(ctx SpecContext) {
		s, err := auth.Acquire(ctx, "one")
		Expect(err).NotTo(HaveOccurred())
		secret := read(ctx)
		secret.Data["auth.json"] = []byte(rotated)
		_, err = auth.Secrets.Update(ctx, secret, metav1.UpdateOptions{})
		Expect(err).NotTo(HaveOccurred())
		Expect(s.Finish(ctx, []byte(original))).To(MatchError(ContainSubstring("changed")))
		Expect(read(ctx).Data["auth.json"]).To(Equal([]byte(rotated)))
	})
	DescribeTable("rejects unsafe replacements", func(ctx SpecContext, data []byte) {
		s, err := auth.Acquire(ctx, "one")
		Expect(err).NotTo(HaveOccurred())
		err = s.Finish(ctx, data)
		Expect(err).To(HaveOccurred())
		Expect(err.Error()).NotTo(ContainSubstring("previous"))
		Expect(read(ctx).Data["auth.json"]).To(Equal([]byte(original)))
	}, Entry("another account", bytes.ReplaceAll([]byte(original), []byte("alice"), []byte("bob"))),
		Entry("missing refresh", bytes.ReplaceAll([]byte(original), []byte("previous"), nil)),
		Entry("truncated", []byte(original[:len(original)-1])))
})
