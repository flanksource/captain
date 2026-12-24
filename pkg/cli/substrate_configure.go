// `captain sandbox substrate configure`: enrolls this machine with a substrate behind a
// client-certificate gateway and writes the backend that reaches it into ~/.captain.yaml.
package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/sandbox/substraterun"
	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/enroll"
	"k8s.io/client-go/kubernetes"
)

// substrateAudience is the audience substrate's control plane accepts service account tokens for.
const substrateAudience = "api.ate-system.svc"

var substrateRoles = []string{"viewer", "editor", "owner"}

func validateSubstrateRole(role string) error {
	if !slices.Contains(substrateRoles, role) {
		return fmt.Errorf("invalid --role %q: choose one of %s", role, strings.Join(substrateRoles, ", "))
	}
	return nil
}

// SubstrateConfigureOptions say which backend to enroll this machine for, in which cluster, and
// as whom.
type SubstrateConfigureOptions struct {
	Backend                string `flag:"backend-name" help:"The substrate backend in ~/.captain.yaml to enroll, created if it doesn't exist"`
	Kubeconfig             string `flag:"kubeconfig" help:"kubeconfig of the substrate's cluster (default: $KUBECONFIG or ~/.kube/config)"`
	KubeContext            string `flag:"kube-context" help:"kubeconfig context of the substrate's cluster (default: current-context)"`
	Namespace              string `flag:"namespace" help:"Namespace of the certificate issuer and the service account" default:"gavel"`
	Issuer                 string `flag:"issuer" help:"cert-manager Issuer that signs the gateway's client certificates" default:"substrate-clients"`
	ServiceAccount         string `flag:"service-account" help:"Service account to act as (default: captain-<your user name>-<hash of your user name and this machine's>)"`
	CreateServiceAccount   bool   `flag:"create-service-account" help:"Create the service account, as the first enrollment of this machine must"`
	GrantAs                string `flag:"grant-as" help:"namespace/name of a service account that owns the atespace, to grant the service account its role as; without it, the grant is left to an owner"`
	Role                   string `flag:"role" help:"Role the service account gets on the atespace" default:"editor"`
	Lifetime               string `flag:"lifetime" help:"How long the certificate and token last; rerun to renew both" default:"2160h"`
	EnvAPI                 string `flag:"env-api" help:"ate-env-api address behind the gateway, such as substrate-env.example.com:443"`
	Control                string `flag:"control" help:"ate-api-server address behind the gateway, such as substrate-api.example.com:443"`
	Template               string `flag:"template" help:"Actor template environments are created from"`
	Atespace               string `flag:"atespace" help:"Atespace environments are created in (default: the backend's, or ate-env)"`
	ModelOnly              bool   `flag:"model-only" help:"Update model access for a saved backend without renewing enrollment"`
	AnthropicAPIKeyURI     string `flag:"anthropic-api-key-uri" help:"Anthropic API key reference (ate-secret://provider/path)"`
	AnthropicOAuthTokenURI string `flag:"anthropic-oauth-token-uri" help:"Anthropic OAuth token reference (ate-secret://provider/path)"`
	OpenAIAPIKeyURI        string `flag:"openai-api-key-uri" help:"OpenAI API key reference (ate-secret://provider/path)"`
	CodexAuthSecret        string `flag:"codex-auth-secret" help:"Annotate namespace/secret for auth.json write-back on trusted private Codex runs. Use 'none' to disconnect locally."`
	CodexLogin             bool   `flag:"codex-login" help:"Use Codex device login to create or renew a dedicated Secret for the same account"`
	ClaudeSetupToken       string `flag:"claude-setup-token" help:"Run claude setup-token and store the resulting token in namespace/secret (requires a terminal)"`
	TrustBundle            string `flag:"trust-bundle" help:"Absolute path of the egress gateway CA inside the environment"`
	Egress                 string `flag:"egress" help:"Additional destinations separated by commas (host, host:port or http://host:port). Use 'none' to remove the saved destinations."`
}

// SubstrateConfigureResult is what enrolling did: who this machine acts as, until when, and
// whether it can reach the substrate.
type SubstrateConfigureResult struct {
	Backend            string    `json:"backend" pretty:"label=Backend"`
	ServiceAccount     string    `json:"serviceAccount" pretty:"label=Service Account"`
	Certificate        string    `json:"certificate" pretty:"label=Certificate"`
	CertificateExpires time.Time `json:"certificateExpires" pretty:"label=Certificate Expires"`
	TokenExpires       time.Time `json:"tokenExpires" pretty:"label=Token Expires"`
	Access             string    `json:"access" pretty:"label=Access"`
	Files              string    `json:"files" pretty:"label=Files"`
	Check              string    `json:"check" pretty:"label=Check"`
}

// substrateFiles are where an enrolled backend's credentials are kept.
type substrateFiles struct{ Cert, Key, Token string }

// RunSubstrateConfigure gets this machine a client certificate for a key made here and a token
// of the service account it acts as, grants the account its role when told whose token may, and
// points the backend at them, then checks the backend reaches its substrate. Rerunning it renews
// the certificate and token.
func RunSubstrateConfigure(ctx context.Context, opts SubstrateConfigureOptions) (SubstrateConfigureResult, error) {
	if strings.TrimSpace(opts.Backend) == "" || !filepath.IsLocal(opts.Backend) || filepath.Base(opts.Backend) != opts.Backend || opts.Backend == "." {
		return SubstrateConfigureResult{}, errors.New("--backend-name must be a non-empty name without directory components")
	}
	if opts.CodexLogin && (opts.CodexAuthSecret == "" || opts.CodexAuthSecret == "none") {
		return SubstrateConfigureResult{}, errors.New("--codex-login requires --codex-auth-secret namespace/name")
	}
	if opts.ModelOnly {
		if err := updateSubstrateModels(ctx, opts); err != nil {
			return SubstrateConfigureResult{}, err
		}
		return SubstrateConfigureResult{Backend: opts.Backend, Check: "Model settings saved"}, nil
	}
	return enrollSubstrate(ctx, opts)
}

func enrollSubstrate(ctx context.Context, opts SubstrateConfigureOptions) (SubstrateConfigureResult, error) {
	if err := validateSubstrateRole(opts.Role); err != nil {
		return SubstrateConfigureResult{}, err
	}
	lifetime, err := time.ParseDuration(opts.Lifetime)
	if err != nil || lifetime <= 0 {
		return SubstrateConfigureResult{}, fmt.Errorf("--lifetime %q must be a positive duration", opts.Lifetime)
	}
	var grantAs *enroll.ServiceAccountRef
	wizard, interactive := ctx.Value(substratePromptKey{}).(substrateWizard)
	if opts.GrantAs != "" {
		if grantAs, err = parseServiceAccountRef(opts.GrantAs); err != nil {
			return SubstrateConfigureResult{}, err
		}
		if interactive {
			grantAs = nil
		}
	}
	me, err := user.Current()
	if err != nil {
		return SubstrateConfigureResult{}, fmt.Errorf("find who you are: %w", err)
	}
	host, err := os.Hostname()
	if err != nil {
		return SubstrateConfigureResult{}, fmt.Errorf("find this machine's name: %w", err)
	}
	account := cmp.Or(opts.ServiceAccount, serviceAccountFor(me.Username, host))
	home, err := os.UserHomeDir()
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	dir := filepath.Join(home, ".captain", "substrate", opts.Backend)
	files := substrateFiles{Cert: filepath.Join(dir, "tls.crt"), Key: filepath.Join(dir, "tls.key"), Token: filepath.Join(dir, "token")}

	// Everything the backend's entry needs is checked before the cluster is touched.
	config, _, err := captainconfig.Load()
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	var existing *captainconfig.SandboxBackend
	if backend, ok := config.Sandbox.Backends[opts.Backend]; ok {
		existing = &backend
	}
	backend, err := enrolledBackend(existing, opts, files)
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	reach, err := substraterun.ClientOptions(api.SandboxConfig{Kind: api.SandboxSubstrate, Name: opts.Backend, Options: backend.Options})
	if err != nil {
		return SubstrateConfigureResult{}, err
	}

	kube := kubeClientOptions{Context: opts.KubeContext, Kubeconfig: opts.Kubeconfig}
	client, _, err := kubernetesClient(kube)
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	cluster, err := kubernetesDynamicClient(kube)
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	if err := enroll.CheckPermissions(ctx, client, enroll.Permissions{
		Namespace: opts.Namespace, ServiceAccount: account, CreateServiceAccount: opts.CreateServiceAccount, GrantAs: grantAs,
	}); err != nil {
		return SubstrateConfigureResult{}, err
	}
	if _, err := enroll.EnsureServiceAccount(ctx, client, opts.Namespace, account, opts.CreateServiceAccount); err != nil {
		return SubstrateConfigureResult{}, err
	}
	issuing, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	certificate, err := enroll.IssueCertificate(issuing, cluster, enroll.CertificateOptions{
		Namespace: opts.Namespace, Issuer: opts.Issuer, Name: account + "-" + strconv.FormatInt(time.Now().Unix(), 36),
		CommonName: me.Username + "@" + host, Lifetime: lifetime,
	})
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	token, tokenExpires, err := enroll.MintToken(ctx, client, opts.Namespace, account, substrateAudience, lifetime)
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return SubstrateConfigureResult{}, err
	}
	staging, err := os.MkdirTemp(dir, ".enroll-")
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	defer func() { _ = os.RemoveAll(staging) }()
	pending := reach
	pending.ClientCertFile = filepath.Join(staging, "tls.crt")
	pending.ClientKeyFile = filepath.Join(staging, "tls.key")
	pending.ControlTokenFile = filepath.Join(staging, "token")
	for path, data := range map[string][]byte{pending.ClientCertFile: certificate.Cert, pending.ClientKeyFile: certificate.Key, pending.ControlTokenFile: []byte(token)} {
		if err := writePrivate(path, data); err != nil {
			return SubstrateConfigureResult{}, err
		}
	}
	grant := substrateGrant{role: opts.Role, as: grantAs}
	if interactive {
		grant, err = wizard.promptGrant(ctx, pending, client, opts.Namespace+"/"+account)
		if err != nil {
			return SubstrateConfigureResult{}, err
		}
	}
	access := "already has access to atespace " + reach.Atespace
	if !interactive || grant.as != nil {
		member := substrate.ServiceAccountMember(opts.Namespace, account)
		access, err = grant.apply(ctx, client, &pending, member)
		if err != nil {
			return SubstrateConfigureResult{}, err
		}
		reach.Atespace = pending.Atespace
	}
	if err := opts.setupLogins(ctx, backend.Options); err != nil {
		return SubstrateConfigureResult{}, err
	}
	for src, dst := range map[string]string{pending.ClientCertFile: files.Cert, pending.ClientKeyFile: files.Key, pending.ControlTokenFile: files.Token} {
		if err := os.Rename(src, dst); err != nil {
			return SubstrateConfigureResult{}, err
		}
	}
	backend.Options["atespace"] = reach.Atespace
	if err := captainconfig.Update(func(cfg *captainconfig.Config) error {
		if cfg.Sandbox.Backends == nil {
			cfg.Sandbox.Backends = map[string]captainconfig.SandboxBackend{}
		}
		if opts.CodexAuthSecret == "" {
			// A disconnect saved since this enrollment read the backend must not be undone by it.
			latest := cfg.Sandbox.Backends[opts.Backend].Options
			for _, key := range []string{"codexAuthSecret", "codexAuthContext"} {
				if value, ok := latest[key]; ok {
					backend.Options[key] = value
				} else {
					delete(backend.Options, key)
				}
			}
		}
		cfg.Sandbox.Backends[opts.Backend] = backend
		return nil
	}); err != nil {
		return SubstrateConfigureResult{}, err
	}
	result := SubstrateConfigureResult{
		Backend: opts.Backend, ServiceAccount: opts.Namespace + "/" + account, Certificate: me.Username + "@" + host,
		CertificateExpires: certificate.NotAfter, TokenExpires: tokenExpires, Access: access, Files: dir,
	}
	templates, err := listTemplates(ctx, reach)
	if err != nil {
		return result, fmt.Errorf("backend %s is saved, but its substrate check failed: %w", opts.Backend, err)
	}
	result.Check = fmt.Sprintf("reached atespace %s: %d templates", reach.Atespace, templates)
	return result, nil
}

// apply makes member a role of the atespace reach names, acting as grantAs through a
// short-lived token kept only for the call. Without grantAs, it says what an owner must add.
func (g substrateGrant) apply(ctx context.Context, client kubernetes.Interface, reach *substrate.Options, member string) (string, error) {
	grantAs, role := g.as, g.role
	if grantAs == nil {
		return fmt.Sprintf("not granted: an owner of atespace %s must make %s its %s, or rerun with --grant-as", reach.Atespace, member, role), nil
	}
	grantor := *reach
	if err := g.token.authorize(ctx, client, &grantor, *grantAs); err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(grantor.ControlTokenFile) }()
	granted, err := grantSubstrateRole(ctx, &grantor, role, member)
	if err != nil {
		return "", fmt.Errorf("grant %s %s as %s/%s: %w", member, role, grantAs.Namespace, grantAs.Name, err)
	}
	reach.Atespace = grantor.Atespace
	if !granted {
		return "already " + role + " of atespace " + reach.Atespace, nil
	}
	return "granted " + role + " of atespace " + reach.Atespace, nil
}

// listTemplates checks the chosen template once enrollment permits reading the atespace.
func listTemplates(ctx context.Context, reach substrate.Options) (int, error) {
	client, err := substrate.Dial(reach)
	if err != nil {
		return 0, err
	}
	defer func() { _ = client.Close() }()
	return client.CheckTemplate(ctx)
}

// enrolledBackend is the backend's entry pointing at files, with the endpoints, template and
// atespace opts gives, and everything else it said kept. A backend that doesn't exist yet needs
// its endpoints and template.
func enrolledBackend(existing *captainconfig.SandboxBackend, opts SubstrateConfigureOptions, files substrateFiles) (captainconfig.SandboxBackend, error) {
	options := map[string]any{}
	if existing != nil {
		if existing.Kind != string(api.SandboxSubstrate) {
			return captainconfig.SandboxBackend{}, fmt.Errorf("sandbox backend %q is a %s backend, not a substrate one", opts.Backend, existing.Kind)
		}
		options = maps.Clone(existing.Options)
	} else {
		var missing []string
		for _, required := range []struct{ flag, value string }{{"--env-api", opts.EnvAPI}, {"--control", opts.Control}, {"--template", opts.Template}} {
			if required.value == "" {
				missing = append(missing, required.flag)
			}
		}
		if len(missing) > 0 {
			return captainconfig.SandboxBackend{}, fmt.Errorf("sandbox backend %q doesn't exist yet: give its %s", opts.Backend, strings.Join(missing, ", "))
		}
	}
	for key, value := range map[string]string{"envAPI": opts.EnvAPI, "control": opts.Control, "template": opts.Template, "atespace": opts.Atespace} {
		if value != "" {
			options[key] = value
		}
	}
	options["clientCert"], options["clientKey"], options["tokenFile"] = files.Cert, files.Key, files.Token
	if err := opts.applyModels(options); err != nil {
		return captainconfig.SandboxBackend{}, err
	}
	return captainconfig.SandboxBackend{Kind: string(api.SandboxSubstrate), Options: options}, nil
}

// notAccountName is what a service account's name can't hold.
var notAccountName = regexp.MustCompile(`[^a-z0-9]+`)

// serviceAccountFor is the service account a person of that user name acts as on host: one per
// machine, so a lost machine's access is revoked alone, and the same one each time it reenrolls.
func serviceAccountFor(username, host string) string {
	machine := sha256.Sum256([]byte(username + "@" + host))
	return "captain-" + strings.Trim(notAccountName.ReplaceAllString(strings.ToLower(username), "-"), "-") + "-" + hex.EncodeToString(machine[:4])
}

// parseServiceAccountRef reads a service account named as namespace/name.
func parseServiceAccountRef(ref string) (*enroll.ServiceAccountRef, error) {
	namespace, name, ok := strings.Cut(ref, "/")
	if !ok || namespace == "" || name == "" || strings.Contains(name, "/") {
		return nil, fmt.Errorf("%q names no service account: give it as namespace/name", ref)
	}
	return &enroll.ServiceAccountRef{Namespace: namespace, Name: name}, nil
}

// writePrivate replaces path with data readable by its owner alone, whatever mode it had.
func writePrivate(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(temp.Name()) }()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}
