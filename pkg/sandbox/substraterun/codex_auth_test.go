package substraterun

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/credsync"
	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	clientapi "k8s.io/client-go/tools/clientcmd/api"
)

var _ = Describe("substrate Codex Secret", func() {
	It("writes the runner's rotated login back through the pinned Kubernetes context before teardown", func(ctx SpecContext) {
		f := newFixture(GinkgoTB())
		var mu sync.Mutex
		secret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "session", Namespace: "private", Annotations: map[string]string{"captain.flanksource.com/write-back": "auth.json"}},
			Data: map[string][]byte{"auth.json": []byte(`{"tokens":{"account_id":"private","id_token":"id","access_token":"first","refresh_token":"previous"}}`)}}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			mu.Lock()
			defer mu.Unlock()
			Expect(r.URL.Path).To(Equal("/api/v1/namespaces/private/secrets/session"))
			if r.Method == http.MethodPut {
				data, err := io.ReadAll(r.Body)
				Expect(err).NotTo(HaveOccurred())
				next := &v1.Secret{}
				_, _, err = scheme.Codecs.UniversalDeserializer().Decode(data, nil, next)
				Expect(err).NotTo(HaveOccurred())
				secret = next
			}
			w.Header().Set("Content-Type", "application/json")
			Expect(json.NewEncoder(w).Encode(secret)).To(Succeed())
		}))
		DeferCleanup(server.Close)
		path := filepath.Join(GinkgoT().TempDir(), "kubeconfig")
		cfg := clientapi.NewConfig()
		cfg.Contexts["private"] = &clientapi.Context{Cluster: "runner"}
		cfg.Clusters["runner"] = &clientapi.Cluster{Server: server.URL}
		Expect(clientcmd.WriteToFile(*cfg, path)).To(Succeed())
		GinkgoT().Setenv("KUBECONFIG", path)
		f.config.Options["codexAuthSecret"] = "private/session"
		f.config.Options["codexAuthContext"] = "private"
		in := f.input("rotate Codex login")
		in.Resolved.Spec.Model = api.Model{Name: "gpt-5.5", Provider: api.OpenAI, Mode: api.ModeAgent}
		backend, err := Substrate(f.config)
		Expect(err).NotTo(HaveOccurred())
		_, err = backend.(*substrateSandbox).RunRemote(ctx, in, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(f.server.Deleted()).To(HaveLen(1))
		mu.Lock()
		defer mu.Unlock()
		Expect(secret.Annotations).To(Equal(map[string]string{"captain.flanksource.com/write-back": "auth.json"}))
		Expect(secret.Data["auth.json"]).To(MatchJSON(`{"tokens":{"account_id":"private","id_token":"id","access_token":"second","refresh_token":"rotated"}}`))
	})

	It("saves a rotation from the real guest file API after cancellation", func(ctx SpecContext) {
		server := substratetest.Start(GinkgoTB())
		client, err := substrate.Dial(server.Options())
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		env, err := client.Create(ctx, substrate.Environment{ID: "runner"})
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(env.Delete)
		seed := []byte(`{"tokens":{"account_id":"private","id_token":"id","access_token":"first","refresh_token":"previous"}}`)
		kube := fake.NewClientset(&v1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "private", Name: "session", Annotations: map[string]string{"captain.flanksource.com/write-back": "auth.json"}}, Data: map[string][]byte{"auth.json": seed}})
		auth := credsync.CodexAuth{Secrets: kube.CoreV1().Secrets("private"), Name: "session"}
		run, cancel := context.WithCancel(ctx)
		defer cancel()
		finish, err := installCodexAuth(run, env, auth)
		Expect(err).NotTo(HaveOccurred())
		updated := bytes.ReplaceAll(bytes.ReplaceAll(seed, []byte("previous"), []byte("rotated")), []byte("first"), []byte("second"))
		Expect(env.WriteFile(ctx, "/tmp/captain-codex/.codex/auth.json", 0600, bytes.NewReader(updated))).To(Succeed())
		cancel()
		Expect(finish()).To(Succeed())
		session, err := auth.Acquire(ctx, "next")
		Expect(err).NotTo(HaveOccurred())
		Expect(session.File).To(Equal(updated))
	})
	It("reserves the login for disposable runners and enables login and model egress", func() {
		raw := map[string]any{"envAPI": "env", "control": "control", "template": "runner", "codexAuthSecret": "private/runner", "codexAuthContext": "test"}
		o, err := decode(raw)
		Expect(err).NotTo(HaveOccurred())
		Expect(o.egress.Passthrough).To(ContainElements(substrate.HostPort{Host: "auth.openai.com", Port: 443}, substrate.HostPort{Host: "chatgpt.com", Port: 443}))
		raw["keepEnvironment"] = true
		raw["environment"] = "shared"
		Expect(ValidateModelAccess(raw)).To(MatchError(ContainSubstring("keepEnvironment")))
	})
})
