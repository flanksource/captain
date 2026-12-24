package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"

	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/rpc"
	"github.com/flanksource/clicky/schemaform"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/spf13/cobra"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	authv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/clientcmd"
	clientapi "k8s.io/client-go/tools/clientcmd/api"
)

var _ = Describe("substrate configure wizard", func() {
	var root, cmd *cobra.Command

	BeforeEach(func() {
		root = &cobra.Command{Use: "substrate", SilenceUsage: true, SilenceErrors: true}
		cmd = AddSubstrateConfigure(root)
		cmd.RunE = func(*cobra.Command, []string) error { return nil }
		rpc.InstallInteractive(root)
	})

	It("uses --backend-name and stays noninteractive for scripted enrollment", func() {
		root.SetArgs([]string{"configure", "--backend-name", "dev"})
		Expect(root.Execute()).To(Succeed())
		Expect(cmd.Flags().Lookup("backend")).To(BeNil())
	})

	It("rejects unsupported roles before enrollment", func(ctx SpecContext) {
		_, err := RunSubstrateConfigure(ctx, SubstrateConfigureOptions{Backend: "dev", Role: "admin"})
		Expect(err).To(MatchError(ContainSubstring("--role")))
	})

	DescribeTable("only offers a grant on permission denial", func(ctx SpecContext, code codes.Code, template string, prompts int, problem string) {
		server := substratetest.Start(GinkgoTB())
		server.RefuseListTemplates = status.Error(code, "template check")
		server.AddTemplate("team", "runner", substrate.Size{CPUMillicores: 1000, MemoryBytes: 1 << 30})
		target := server.Options()
		target.Atespace, target.Template = "team", template
		calls := 0
		wizard := substrateWizard{grantAs: "ci/owner", ask: func(_ context.Context, form clicky.PromptFormOptions) (map[string]any, error) {
			calls++
			Expect(form.Title).To(And(ContainSubstring("team"), ContainSubstring("ci/runner")))
			Expect(form.Default["value"]).To(BeFalse())
			return map[string]any{"value": false}, nil
		}}
		grant, err := wizard.promptGrant(ctx, target, nil, "ci/runner")
		Expect(calls).To(Equal(prompts))
		Expect(grant.as).To(BeNil())
		if problem != "" {
			Expect(err).To(MatchError(ContainSubstring(problem)))
		} else {
			Expect(err).NotTo(HaveOccurred())
		}
	}, Entry("already authorized", codes.OK, "runner", 0, ""),
		Entry("declines access", codes.PermissionDenied, "runner", 1, "PermissionDenied"),
		Entry("expired credentials", codes.Unauthenticated, "runner", 0, "Unauthenticated"),
		Entry("unavailable service", codes.Unavailable, "runner", 0, "Unavailable"),
		Entry("unregistered template", codes.OK, "missing", 0, "not registered"))

	DescribeTable("refuses to submit an incomplete grant", func(ctx SpecContext, role, grantAs, problem string) {
		wizard := substrateWizard{grantAs: "ci/owner", ask: func(_ context.Context, form clicky.PromptFormOptions) (map[string]any, error) {
			Expect(form.Default["grant-as"]).To(Equal("ci/owner"))
			Expect(form.Default["role"]).To(BeEmpty())
			schema, err := schemaform.Parse(form.Schema)
			Expect(err).NotTo(HaveOccurred())
			Expect(schema.Required).To(ContainElements("role", "grant-as"))
			Expect(schema.Properties["role"].Enum).To(ConsistOf("viewer", "editor", "owner"))
			return map[string]any{"role": role, "grant-as": grantAs}, nil
		}}
		_, err := wizard.selectGrant(ctx, nil, "")
		Expect(err).To(MatchError(ContainSubstring(problem)))
	}, Entry("no role selected", "", "ci/owner", "role"),
		Entry("unknown role", "admin", "ci/owner", "role"),
		Entry("cleared grantor", "editor", "", "grant-as"),
		Entry("invalid grantor", "editor", "owner", "namespace/name"))

	DescribeTable("checks global and selected atespace owners", func(denyAll bool, choice, problem string) {
		server := substratetest.Start(GinkgoTB())
		server.Atespaces = []string{"team", "ate-env"}
		server.RefuseListTemplates = status.Error(codes.PermissionDenied, "cannot list templates")
		server.ListPageSize = 1
		server.SetRoleMembers("", map[string][]string{"owner": {"user:system:serviceaccount:infra:admin", "user:person"}})
		server.SetRoleMembers("team", map[string][]string{
			"owner":  {"user:system:serviceaccount:infra:admin", "user:system:serviceaccount:team:grant", "user:system:serviceaccount:team:denied"},
			"editor": {"user:system:serviceaccount:team:editor"},
		})
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, ".captain.yaml")
		Expect(os.WriteFile(path, []byte(fmt.Sprintf("sandbox:\n  backends:\n    dev:\n      kind: substrate\n      envAPI: %s\n      control: %s\n      template: runner\n      atespace: old\n", server.Options().EnvAPI, server.Options().Control)), 0600)).To(Succeed())
		captainconfig.SetPathForTesting(path)
		DeferCleanup(captainconfig.SetPathForTesting, "")
		var reviewed []string
		kube := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			if r.URL.Path == "/api/v1/pods" {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[]}`))
				return
			}
			Expect(r.URL.Path).To(Equal("/apis/authorization.k8s.io/v1/selfsubjectaccessreviews"))
			var review authv1.SelfSubjectAccessReview
			body, err := io.ReadAll(r.Body)
			Expect(err).NotTo(HaveOccurred())
			_, _, err = scheme.Codecs.UniversalDeserializer().Decode(body, nil, &review)
			Expect(err).NotTo(HaveOccurred())
			attr := review.Spec.ResourceAttributes
			Expect(attr.Verb + " " + attr.Resource + "/" + attr.Subresource).To(Equal("create serviceaccounts/token"))
			reviewed = append(reviewed, attr.Namespace+"/"+attr.Name)
			review.Status.Allowed = !denyAll && attr.Name != "denied"
			w.Header().Set("Content-Type", "application/json")
			Expect(json.NewEncoder(w).Encode(review)).To(Succeed())
		}))
		DeferCleanup(kube.Close)
		cfg := clientapi.NewConfig()
		cfg.Clusters["test"] = &clientapi.Cluster{Server: kube.URL}
		cfg.Contexts["dev"] = &clientapi.Context{Cluster: "test"}
		cfg.CurrentContext = "dev"
		config := filepath.Join(dir, "config")
		Expect(clientcmd.WriteToFile(*cfg, config)).To(Succeed())
		cmd.PreRunE = substrateConfigurePreRun(func(_ context.Context, form clicky.PromptFormOptions) (map[string]any, error) {
			switch form.Title {
			case "Substrate backend":
				form.Default["discover"] = false
			case "Enroll dev on dev":
				schema, err := schemaform.Parse(form.Schema)
				Expect(err).NotTo(HaveOccurred())
				Expect(schema.Required).To(ContainElement("atespace"))
				Expect(schema.Properties["atespace"].Enum).To(Equal([]any{"ate-env", "team"}))
				Expect(form.Default["atespace"]).To(BeEmpty())
				form.Default["atespace"] = "team"
			case "Model access for dev":
				return form.Default, nil
			default:
				if strings.HasPrefix(form.Title, "Read access policies") {
					return map[string]any{"read-as": "infra/admin"}, nil
				}
				schema, err := schemaform.Parse(form.Schema)
				Expect(err).NotTo(HaveOccurred())
				if schema.Properties["value"] != nil {
					return map[string]any{"value": true}, nil
				}
				Expect(schema.Required).To(ContainElement("grant-as"))
				Expect(schema.Properties["grant-as"].Enum).To(Equal([]any{"infra/admin", "team/grant"}))
				if problem == "" {
					return schemaform.Run(cmd.Context(), form.Schema, schemaform.Options{
						Accessible: true, Input: strings.NewReader("2\n2\n"), Output: io.Discard,
					})
				}
				return map[string]any{"grant-as": choice, "role": "editor"}, nil
			}
			return form.Default, nil
		})
		root.SetArgs([]string{"configure", "-i", "--kubeconfig", config})
		Expect(root.Execute()).To(Succeed())
		client, _, err := kubernetesClient(kubeClientOptions{Context: "dev", Kubeconfig: config})
		Expect(err).NotTo(HaveOccurred())
		target := server.Options()
		target.Atespace = cmd.Flag("atespace").Value.String()
		target.ControlTokenFile = filepath.Join(dir, "token")
		Expect(os.WriteFile(target.ControlTokenFile, []byte("machine-token"), 0600)).To(Succeed())
		wizard := cmd.Context().Value(substratePromptKey{}).(substrateWizard)
		grant, err := wizard.promptGrant(cmd.Context(), target, client, "team/runner")
		if denyAll {
			// No owner is mintable, so the wizard falls back to asking which account may read policies.
			Expect(reviewed).To(ConsistOf("infra/admin", "team/grant", "team/denied", "infra/admin"))
		} else {
			Expect(reviewed).To(ConsistOf("infra/admin", "team/grant", "team/denied"))
		}
		if problem != "" {
			Expect(err).To(MatchError(ContainSubstring(problem)))
			Expect(grant.as).To(BeNil())
			return
		}
		Expect(err).NotTo(HaveOccurred())
		Expect(grant.as.Namespace + "/" + grant.as.Name).To(Equal(choice))
		Expect(grant.role).To(Equal("editor"))
	}, Entry("offers only accounts whose tokens the caller can mint", false, "team/grant", ""),
		Entry("rejects an answer outside the list", false, "team/denied", "not an eligible"),
		Entry("refuses enrollment when all token requests are forbidden", true, "", "cannot mint a token"))

	It("never creates a policy under a missing atespace and lists available choices", func(ctx SpecContext) {
		server := substratetest.Start(GinkgoTB())
		options := server.Options()
		options.Atespace = "missing"
		client, err := substrate.Dial(options)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		_, err = client.Grant(ctx, "owner", substrate.ServiceAccountMember("team", "runner"))
		Expect(err).To(MatchError(And(ContainSubstring("missing"), ContainSubstring("--atespace"), ContainSubstring("ate-env"))))
		_, created := server.AccessPolicy("missing")
		Expect(created).To(BeFalse())
	})

	It("asks before granting in a replacement atespace with the grantor's credentials", func(ctx SpecContext) {
		server := substratetest.Start(GinkgoTB())
		options := server.Options()
		options.Atespace = "missing"
		ask := substrateForm(func(_ context.Context, form clicky.PromptFormOptions) (map[string]any, error) {
			Expect(form.Title).To(ContainSubstring("missing"))
			Expect(form.Title).To(ContainSubstring("owner"))
			return schemaform.Run(ctx, form.Schema, schemaform.Options{
				Accessible: true, Input: strings.NewReader("1\n"), Output: io.Discard,
			})
		})
		member := substrate.ServiceAccountMember("team", "runner")
		granted, err := grantSubstrateRole(context.WithValue(ctx, substratePromptKey{}, substrateWizard{ask: ask}), &options, "owner", member)
		Expect(err).NotTo(HaveOccurred())
		Expect(granted).To(BeTrue())
		Expect(options.Atespace).To(Equal("ate-env"))
		_, created := server.AccessPolicy("missing")
		Expect(created).To(BeFalse())
		_, created = server.AccessPolicy("ate-env")
		Expect(created).To(BeTrue())
	})

	It("checks the chosen template against the authenticated atespace and reports available alternatives", func(ctx SpecContext) {
		server := substratetest.Start(GinkgoTB())
		options := server.Options()
		options.Atespace = "ate-env"
		options.Template = "gavel-runner"
		server.AddTemplate(options.Atespace, "custom-runner", substrate.Size{CPUMillicores: 1000, MemoryBytes: 1 << 30})
		_, err := listTemplates(ctx, options)
		Expect(err).To(MatchError(ContainSubstring(`template "gavel-runner" is not registered in atespace "ate-env" (available: [custom-runner])`)))
		options.Template = "custom-runner"
		Expect(listTemplates(ctx, options)).To(Equal(1))
	})

	It("uses the selected namespace without discovery and keeps the backend name in sync", func() {
		path := filepath.Join(GinkgoT().TempDir(), "config")
		cfg := clientapi.NewConfig()
		cfg.Contexts["dev"] = &clientapi.Context{Namespace: "dev-team"}
		cfg.Contexts["other"] = &clientapi.Context{Namespace: "other-team"}
		cfg.CurrentContext = "other"
		Expect(clientcmd.WriteToFile(*cfg, path)).To(Succeed())
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		calls := 0
		cmd.PreRunE = substrateConfigurePreRun(func(ctx context.Context, form clicky.PromptFormOptions) (map[string]any, error) {
			calls++
			if calls == 1 {
				return schemaform.Run(ctx, form.Schema, schemaform.Options{
					Default: form.Default, Accessible: true, Input: strings.NewReader("1\n\nn\n"), Output: io.Discard,
				})
			}
			Expect(form.Default["namespace"]).To(Equal("dev-team"))
			Expect(form.Title).To(Equal("Enroll dev on dev"))
			return nil, clicky.ErrPromptCancelled
		})
		root.SetArgs([]string{"configure", "-i", "--kubeconfig", path})
		Expect(root.Execute()).To(MatchError(clicky.ErrPromptCancelled))
		Expect(cmd.Flags().Changed("namespace")).To(BeFalse())
	})

	It("prefills both HTTPS gateway addresses and the issuer namespace when there are no ingresses", func() {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/apis/networking.k8s.io/v1/ingresses":
				fmt.Fprint(w, `{"kind":"IngressList","apiVersion":"networking.k8s.io/v1","items":[]}`)
			case "/apis/gateway.networking.k8s.io/v1/gateways":
				fmt.Fprint(w, `{"kind":"GatewayList","apiVersion":"gateway.networking.k8s.io/v1","items":[
					{"metadata":{"name":"ate-env-api","namespace":"ate-env"},"spec":{"listeners":[{"protocol":"HTTPS","hostname":"env.example.com","port":443}]}},
					{"metadata":{"name":"ate-api-server","namespace":"ate-system"},"spec":{"listeners":[{"protocol":"HTTP","hostname":"redirect.example.com","port":80},{"protocol":"HTTPS","hostname":"api.example.com","port":8443}]}}
				]}`)
			case "/apis/cert-manager.io/v1/issuers":
				fmt.Fprint(w, `{"kind":"IssuerList","apiVersion":"cert-manager.io/v1","items":[
					{"metadata":{"name":"other","namespace":"ate-system"}},
					{"metadata":{"name":"substrate-clients","namespace":"gavel"}}
				]}`)
			default:
				http.NotFound(w, r)
			}
		}))
		DeferCleanup(server.Close)
		path := filepath.Join(GinkgoT().TempDir(), "config")
		cfg := clientapi.NewConfig()
		cfg.Clusters["test"] = &clientapi.Cluster{Server: server.URL}
		cfg.Contexts["substrate"] = &clientapi.Context{Cluster: "test", Namespace: "ate-system"}
		cfg.CurrentContext = "substrate"
		Expect(clientcmd.WriteToFile(*cfg, path)).To(Succeed())
		GinkgoT().Setenv("KUBECONFIG", path)
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())
		cmd.PreRunE = substrateConfigurePreRun(func(_ context.Context, form clicky.PromptFormOptions) (map[string]any, error) {
			if form.Title == "Substrate backend" {
				return form.Default, nil
			}
			Expect(form.Default).To(HaveKeyWithValue("env-api", "env.example.com:443"))
			Expect(form.Default).To(HaveKeyWithValue("control", "api.example.com:8443"))
			Expect(form.Default).To(HaveKeyWithValue("namespace", "gavel"))
			Expect(form.Default).To(HaveKeyWithValue("template", "gavel-runner"))
			schema, err := schemaform.Parse(form.Schema)
			Expect(err).NotTo(HaveOccurred())
			Expect(schema.Properties).NotTo(HaveKey("role"))
			Expect(schema.Properties).NotTo(HaveKey("grant-as"))
			return nil, clicky.ErrPromptCancelled
		})
		root.SetArgs([]string{"configure"})
		Expect(root.Execute()).To(MatchError(clicky.ErrPromptCancelled))
	})

	DescribeTable("selects a context before looking up the two ingress endpoints", func(args []string) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Path != "/apis/networking.k8s.io/v1/ingresses" {
				http.NotFound(w, r)
				return
			}
			fmt.Fprint(w, `{"kind":"IngressList","apiVersion":"networking.k8s.io/v1","items":[
				{"metadata":{"name":"ate-env-api","namespace":"ate-env","annotations":{"nginx.ingress.kubernetes.io/auth-tls-secret":"clients/client-ca"}},"spec":{"rules":[{"host":"env.example.com"}]}},
				{"metadata":{"name":"ate-api-server","namespace":"ate-system"},"spec":{"rules":[{"host":"api.example.com"}]}}
			]}`)
		}))
		DeferCleanup(server.Close)
		path := filepath.Join(GinkgoT().TempDir(), "config")
		cfg := clientapi.NewConfig()
		cfg.Clusters["test"] = &clientapi.Cluster{Server: server.URL}
		cfg.Contexts["dev"] = &clientapi.Context{Cluster: "test", Namespace: "dev-team"}
		cfg.Contexts["other"] = &clientapi.Context{Cluster: "missing"}
		cfg.CurrentContext = "other"
		Expect(clientcmd.WriteToFile(*cfg, path)).To(Succeed())
		GinkgoT().Setenv("KUBECONFIG", path)
		GinkgoT().Setenv("HOME", GinkgoT().TempDir())

		calls := 0
		ask := func(_ context.Context, form clicky.PromptFormOptions) (map[string]any, error) {
			calls++
			var schema struct{ Properties map[string]map[string]any }
			Expect(json.Unmarshal(form.Schema, &schema)).To(Succeed())
			if calls == 1 {
				Expect(schema.Properties["kube-context"]["enum"]).To(Equal([]any{"dev", "other"}))
				if len(args) == 0 {
					Expect(form.Default["kube-context"]).To(Equal("other"))
					Expect(form.Default["backend-name"]).To(Equal("other"))
				} else {
					Expect(form.Default["kube-context"]).To(Equal("dev"))
					Expect(form.Default["backend-name"]).To(Equal("demo"))
				}
				return map[string]any{"backend-name": "demo", "kube-context": "dev", "discover": true}, nil
			}
			if calls == 3 {
				Expect(form.Title).To(Equal("Model access for demo"))
				Expect(schema.Properties).To(HaveKey("anthropic-api-key-uri"))
				Expect(schema.Properties).To(HaveKey("anthropic-oauth-token-uri"))
				Expect(schema.Properties).To(HaveKey("claude-setup-token"))
				Expect(form.Default["claude-setup-token"]).To(Equal(""))
				Expect(schema.Properties).To(HaveKey("openai-api-key-uri"))
				return map[string]any{"anthropic-api-key-uri": "ate-secret://example/claude/key", "egress": "registry.example.com"}, nil
			}
			Expect(calls).To(Equal(2))
			Expect(schema.Properties["env-api"]["enum"]).To(ContainElement("env.example.com:443"))
			Expect(schema.Properties["control"]["enum"]).To(ContainElement("api.example.com:443"))
			if len(args) > 0 {
				Expect(form.Default["namespace"]).To(Equal("explicit"))
				Expect(form.Default["control"]).To(Equal("custom.example.com:443"))
				Expect(form.Default["template"]).To(Equal("runner"))
			} else {
				Expect(form.Default["namespace"]).To(Equal("clients"))
				Expect(form.Default["control"]).To(Equal("api.example.com:443"))
			}
			Expect(form.Default["env-api"]).To(Equal("env.example.com:443"))
			return map[string]any{"env-api": "env.example.com:443", "control": "api.example.com:443", "template": "runner"}, nil
		}
		cmd.PreRunE = substrateConfigurePreRun(ask)
		root.SetArgs(append([]string{"configure"}, args...))
		Expect(root.Execute()).To(Succeed())
		Expect(calls).To(Equal(3))
		Expect(cmd.Flags().GetString("anthropic-api-key-uri")).To(Equal("ate-secret://example/claude/key"))
		Expect(cmd.Flags().GetString("egress")).To(Equal("registry.example.com"))
		Expect(cmd.Flags().GetString("kube-context")).To(Equal("dev"))
		Expect(cmd.Flags().GetString("control")).To(Equal("api.example.com:443"))
		if len(args) > 0 {
			Expect(cmd.Flag("grant-as").Value.String()).To(Equal("ci/owner"))
		} else {
			Expect(cmd.Flag("grant-as").Changed).To(BeFalse())
		}
		Expect(cmd.Flags().GetString("role")).To(Equal("editor"))
	}, Entry("without options", []string{}), Entry("with -i and presets", []string{
		"-i", "--template", "runner", "--grant-as", "ci/owner", "--backend-name", "demo",
		"--kube-context", "dev", "--namespace", "explicit", "--control", "custom.example.com:443",
	}))
})
