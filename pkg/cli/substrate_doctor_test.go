package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	v1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	clientapi "k8s.io/client-go/tools/clientcmd/api"
)

var _ = Describe("substrate doctor", func() {
	var home string
	var server *substratetest.Server

	BeforeEach(func() {
		home = GinkgoT().TempDir()
		server = substratetest.Start(GinkgoTB())
		server.AddTemplate("ate-env", "runner", substrate.Size{CPUMillicores: 1000, MemoryBytes: 1 << 30})
		opts := server.Options()
		config := fmt.Sprintf(`sandbox:
  backends:
    local:
      kind: docker
    demo:
      kind: substrate
      envAPI: %s
      control: %s
      template: runner
      credentials:
        - provider: anthropic
          auth: api-key
          uri: ate-secret://k8s.io/default/demo/private-ref/key
      trustBundle: /run/ate/egress-trust-bundle/trust-bundle.pem
    stale:
      kind: substrate
      envAPI: %s
      control: %s
      template: gone
`, opts.EnvAPI, opts.Control, opts.EnvAPI, opts.Control)
		Expect(os.WriteFile(filepath.Join(home, ".captain.yaml"), []byte(config), 0600)).To(Succeed())
	})

	run := func(ctx SpecContext, args ...string) (string, string, error) {
		self, err := os.Executable()
		Expect(err).NotTo(HaveOccurred())
		cmd := exec.CommandContext(ctx, self, args...)
		cmd.Env = append(os.Environ(), captainAsCaptainEnv+"=1", "HOME="+home)
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err = cmd.Run()
		return stdout.String(), stderr.String(), err
	}

	DescribeTable("checks a named backend through either path", func(ctx SpecContext, path []string) {
		out, stderr, err := run(ctx, append(path, "doctor", "--backend-name", "demo", "--json")...)
		Expect(err).NotTo(HaveOccurred(), stderr)
		var checks []map[string]any
		Expect(json.Unmarshal([]byte(out), &checks)).To(Succeed(), out)
		Expect(checks).To(ContainElements(
			HaveKeyWithValue("check", "Environment API"), HaveKeyWithValue("check", "Actor template"),
			HaveKeyWithValue("check", "Model credentials"), HaveKeyWithValue("check", "Trust bundle"),
			And(HaveKeyWithValue("check", "Claude token"), HaveKeyWithValue("detail", ContainSubstring("API key"))),
			And(HaveKeyWithValue("check", "Egress"), HaveKeyWithValue("detail", ContainSubstring("api.anthropic.com"))),
		))
		Expect(out).NotTo(ContainSubstring("private-ref"))
		Expect(checks).To(HaveEach(And(HaveKeyWithValue("backend", "demo"), HaveKeyWithValue("status", "ok"))))
		_, exists := server.AccessPolicy("ate-env")
		Expect(exists).To(BeFalse())
	}, Entry("canonical", []string{"sandbox", "substrate"}), Entry("alias", []string{"substrate"}))

	It("reports healthy and broken backends together and exits nonzero", func(ctx SpecContext) {
		out, _, err := run(ctx, "substrate", "doctor", "--json")
		Expect(err).To(HaveOccurred())
		var checks []map[string]any
		Expect(json.Unmarshal([]byte(out), &checks)).To(Succeed(), out)
		Expect(checks).To(ContainElements(
			HaveKeyWithValue("backend", "demo"),
			And(HaveKeyWithValue("backend", "stale"), HaveKeyWithValue("status", "failed"), HaveKeyWithValue("check", "Model credentials")),
			And(HaveKeyWithValue("backend", "stale"), HaveKeyWithValue("status", "failed"), HaveKeyWithValue("check", "Egress")),
			And(HaveKeyWithValue("backend", "stale"), HaveKeyWithValue("status", "failed"), HaveKeyWithValue("detail", And(ContainSubstring("gone"), ContainSubstring("runner")))),
		))
		Expect(out).NotTo(ContainSubstring("local"))
	}, SpecTimeout(30*time.Second))

	It("configures model access locally without renewing or dropping other settings", func(ctx SpecContext) {
		out, stderr, err := run(ctx, "substrate", "configure", "--backend-name", "demo", "--model-only",
			"--openai-api-key-uri", "ate-secret://k8s.io/default/demo/second-ref/key", "--egress", "proxy.example.com,registry.example.com:8443", "--json")
		Expect(err).NotTo(HaveOccurred(), stderr)
		Expect(out).NotTo(ContainSubstring("second-ref"))
		out, stderr, err = run(ctx, "substrate", "doctor", "--backend-name", "demo", "--json")
		Expect(err).NotTo(HaveOccurred(), stderr)
		Expect(out).To(And(ContainSubstring("api.openai.com"), ContainSubstring("api.anthropic.com"), ContainSubstring("proxy.example.com"), ContainSubstring("registry.example.com:8443")))
		Expect(out).NotTo(ContainSubstring("second-ref"))
	})

	DescribeTable("marks the selected Secret during setup and pins its context without renewing enrollment", func(ctx SpecContext, login bool) {
		var mu sync.Mutex
		seed := []byte(`{"tokens":{"access_token":"first","refresh_token":"private-refresh","id_token":"id","account_id":"team"}}`)
		secret := &v1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "private", Name: "session"}, Data: map[string][]byte{"auth.json": seed}}
		if login {
			secret = nil
		}
		kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			mu.Lock()
			defer mu.Unlock()
			if r.URL.Path == "/api/v1/namespaces/demo/secrets/private-ref" {
				Expect(r.Method).To(Equal(http.MethodGet))
				http.Error(w, "private-ref", http.StatusForbidden)
				return
			}
			if r.Method == http.MethodPost {
				Expect(login).To(BeTrue())
				Expect(r.URL.Path).To(Equal("/api/v1/namespaces/private/secrets"))
			} else {
				Expect(r.URL.Path).To(Equal("/api/v1/namespaces/private/secrets/session"))
			}
			if r.Method == http.MethodGet && secret == nil {
				http.NotFound(w, r)
				return
			}
			if r.Method == http.MethodPut || r.Method == http.MethodPost {
				body, err := io.ReadAll(r.Body)
				Expect(err).NotTo(HaveOccurred())
				next := &v1.Secret{}
				_, _, err = scheme.Codecs.UniversalDeserializer().Decode(body, nil, next)
				Expect(err).NotTo(HaveOccurred())
				secret = next
			}
			w.Header().Set("Content-Type", "application/json")
			Expect(json.NewEncoder(w).Encode(secret)).To(Succeed())
		}))
		DeferCleanup(kube.Close)
		cfg := clientapi.NewConfig()
		cfg.Contexts["private-runner"] = &clientapi.Context{Cluster: "test"}
		cfg.Clusters["test"] = &clientapi.Cluster{Server: kube.URL}
		path := filepath.Join(home, "testconfig")
		Expect(clientcmd.WriteToFile(*cfg, path)).To(Succeed())
		GinkgoT().Setenv("KUBECONFIG", path)
		args := []string{"substrate", "configure", "--backend-name", "demo", "--model-only",
			"--codex-auth-secret", "private/session", "--kube-context", "private-runner"}
		if login {
			self, err := os.Executable()
			Expect(err).NotTo(HaveOccurred())
			Expect(os.Symlink(self, filepath.Join(home, "codex"))).To(Succeed())
			GinkgoT().Setenv("PATH", home)
			GinkgoT().Setenv("CAPTAIN_E2E_CODEX_LOGIN", "1")
			args = append(args, "--codex-login")
		}
		_, stderr, err := run(ctx, args...)
		Expect(err).NotTo(HaveOccurred(), stderr)
		mu.Lock()
		got := secret.DeepCopy()
		mu.Unlock()
		Expect(got.Annotations).To(Equal(map[string]string{"captain.flanksource.com/write-back": "auth.json"}))
		Expect(got.Data["auth.json"]).To(Equal(seed))
		out, stderr, err := run(ctx, "substrate", "doctor", "--backend-name", "demo", "--json")
		Expect(err).NotTo(HaveOccurred(), stderr)
		Expect(out + stderr).NotTo(ContainSubstring("private-refresh"))
		Expect(out + stderr).NotTo(ContainSubstring("private-ref"))
		Expect(out).To(ContainSubstring("cannot read gateway Secret in private-runner"))
		saved, err := os.ReadFile(filepath.Join(home, ".captain.yaml"))
		Expect(err).NotTo(HaveOccurred())
		Expect(string(saved)).To(And(ContainSubstring("codexAuthSecret: private/session"), ContainSubstring("codexAuthContext: private-runner")))
		_, stderr, err = run(ctx, "substrate", "configure", "--backend-name", "demo", "--model-only",
			"--openai-api-key-uri", "ate-secret://k8s.io/default/demo/key/value")
		Expect(err).To(HaveOccurred())
		Expect(stderr).To(ContainSubstring("codexAuthSecret"))
		Expect(os.ReadFile(filepath.Join(home, ".captain.yaml"))).To(Equal(saved))
	}, Entry("existing login", false), Entry("new device login", true))

	It("refuses plaintext credentials before changing the saved backend", func(ctx SpecContext) {
		path := filepath.Join(home, ".captain.yaml")
		before, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		out, stderr, err := run(ctx, "substrate", "configure", "--backend-name", "demo", "--model-only", "--openai-api-key-uri", "plain-text-test-value")
		Expect(err).To(HaveOccurred())
		Expect(stderr).To(ContainSubstring("ate-secret://"))
		Expect(out + stderr).NotTo(ContainSubstring("plain-text-test-value"))
		Expect(os.ReadFile(path)).To(Equal(before))
	})
})
