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

// SubstrateConfigureOptions say which backend to enroll this machine for, in which cluster, and
// as whom.
type SubstrateConfigureOptions struct {
	Backend              string `flag:"backend" args:"true" help:"The substrate backend in ~/.captain.yaml to enroll, created if it doesn't exist"`
	Kubeconfig           string `flag:"kubeconfig" help:"kubeconfig of the substrate's cluster (default: $KUBECONFIG or ~/.kube/config)"`
	KubeContext          string `flag:"kube-context" help:"kubeconfig context of the substrate's cluster (default: current-context)"`
	Namespace            string `flag:"namespace" help:"Namespace of the certificate issuer and the service account" default:"gavel"`
	Issuer               string `flag:"issuer" help:"cert-manager Issuer that signs the gateway's client certificates" default:"substrate-clients"`
	ServiceAccount       string `flag:"service-account" help:"Service account to act as (default: captain-<your user name>-<hash of your user name and this machine's>)"`
	CreateServiceAccount bool   `flag:"create-service-account" help:"Create the service account, as the first enrollment of this machine must"`
	GrantAs              string `flag:"grant-as" help:"namespace/name of a service account that owns the atespace, to grant the service account its role as; without it, the grant is left to an owner"`
	Role                 string `flag:"role" help:"Role the service account gets on the atespace" default:"editor"`
	Lifetime             string `flag:"lifetime" help:"How long the certificate and token last; rerun to renew both" default:"2160h"`
	EnvAPI               string `flag:"env-api" help:"ate-env-api address behind the gateway, such as substrate-env.example.com:443"`
	Control              string `flag:"control" help:"ate-api-server address behind the gateway, such as substrate-api.example.com:443"`
	Template             string `flag:"template" help:"Actor template environments are created from"`
	Atespace             string `flag:"atespace" help:"Atespace environments are created in (default: the backend's, or ate-env)"`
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
	if opts.Backend == "" {
		return SubstrateConfigureResult{}, errors.New("name the substrate backend to enroll")
	}
	lifetime, err := time.ParseDuration(opts.Lifetime)
	if err != nil || lifetime <= 0 {
		return SubstrateConfigureResult{}, fmt.Errorf("--lifetime %q must be a positive duration", opts.Lifetime)
	}
	var grantAs *enroll.ServiceAccountRef
	if opts.GrantAs != "" {
		if grantAs, err = parseServiceAccountRef(opts.GrantAs); err != nil {
			return SubstrateConfigureResult{}, err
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
	for path, data := range map[string][]byte{files.Cert: certificate.Cert, files.Key: certificate.Key, files.Token: []byte(token)} {
		if err := writePrivate(path, data); err != nil {
			return SubstrateConfigureResult{}, err
		}
	}
	member := substrate.ServiceAccountMember(opts.Namespace, account)
	access, err := grantAccess(ctx, client, reach, dir, grantAs, opts.Role, member)
	if err != nil {
		return SubstrateConfigureResult{}, err
	}
	if err := captainconfig.Update(func(cfg *captainconfig.Config) error {
		if cfg.Sandbox.Backends == nil {
			cfg.Sandbox.Backends = map[string]captainconfig.SandboxBackend{}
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
		return result, fmt.Errorf("backend %s is saved, but reaching its substrate failed: %w", opts.Backend, err)
	}
	result.Check = fmt.Sprintf("reached atespace %s: %d templates", reach.Atespace, templates)
	return result, nil
}

// grantAccess makes member a role of the atespace reach names, acting as grantAs through a
// short-lived token kept only for the call. Without grantAs, it says what an owner must add.
func grantAccess(ctx context.Context, client kubernetes.Interface, reach substrate.Options, dir string, grantAs *enroll.ServiceAccountRef, role, member string) (string, error) {
	if grantAs == nil {
		return fmt.Sprintf("not granted: an owner of atespace %s must make %s its %s, or rerun with --grant-as", reach.Atespace, member, role), nil
	}
	// Kubernetes mints no token shorter than ten minutes.
	token, _, err := enroll.MintToken(ctx, client, grantAs.Namespace, grantAs.Name, substrateAudience, 10*time.Minute)
	if err != nil {
		return "", err
	}
	reach.ControlTokenFile = filepath.Join(dir, "grant-token")
	if err := writePrivate(reach.ControlTokenFile, []byte(token)); err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(reach.ControlTokenFile) }()
	granter, err := substrate.Dial(reach)
	if err != nil {
		return "", err
	}
	defer func() { _ = granter.Close() }()
	granted, err := granter.Grant(ctx, role, member)
	if err != nil {
		return "", fmt.Errorf("grant %s %s as %s/%s: %w", member, role, grantAs.Namespace, grantAs.Name, err)
	}
	if !granted {
		return "already " + role + " of atespace " + reach.Atespace, nil
	}
	return "granted " + role + " of atespace " + reach.Atespace, nil
}

// listTemplates counts the templates of the atespace reach names, as the backend sees them.
func listTemplates(ctx context.Context, reach substrate.Options) (int, error) {
	client, err := substrate.Dial(reach)
	if err != nil {
		return 0, err
	}
	defer func() { _ = client.Close() }()
	templates, err := client.ListTemplates(ctx)
	return len(templates), err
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
