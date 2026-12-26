// A substrate backend's options, as ~/.captain.yaml spells them: how to reach the substrate, the
// image the environment runs, what it may reach, and the program that runs the run in it.
package substraterun

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/substrate"
)

// backendOptions is what a substrate backend's options say, keyed as ~/.captain.yaml keys them.
type backendOptions struct {
	CodexAuthSecret  string              `json:"codexAuthSecret"`
	CodexAuthContext string              `json:"codexAuthContext"`
	EnvAPI           string              `json:"envAPI"`
	Control          string              `json:"control"`
	TokenFile        string              `json:"tokenFile"`
	CAFile           string              `json:"caFile"`
	ClientCert       string              `json:"clientCert"`
	ClientKey        string              `json:"clientKey"`
	Atespace         string              `json:"atespace"`
	Template         string              `json:"template"`
	TrustBundle      string              `json:"trustBundle"`
	Egress           []string            `json:"egress"`
	Credentials      []credentialOptions `json:"credentials"`
	Command          *[]string           `json:"command"`
	// Policy is the layer beneath every run's sandbox policy: its network's allowedDomains are
	// reached by a run that states none of its own, and its $within lists those a run may ask for.
	Policy *api.NativeSandboxPolicy `json:"policy"`
	// MaxLifetime is the longest a run may last. An environment of the backend's older than that
	// was left behind by a caller that died, and is swept.
	MaxLifetime string `json:"maxLifetime"`
	// Environment and Ref are a run's own, for a caller that builds each run's selection: the ID
	// of the run's environment, and the commit the run starts from instead of the caller's
	// checkout.
	Environment string `json:"environment"`
	Ref         string `json:"ref"`
	// KeepEnvironment runs in Environment, which the caller created and keeps between runs, as
	// it is, caches and all: the run opens it rather than creating it, starts in an empty run
	// directory, and leaves it running when it ends.
	KeepEnvironment bool `json:"keepEnvironment"`
	// Branch is a run's own: the branch its commits come back on, in the run's repository.
	Branch string `json:"branch"`
	// Env is a run's own variables for the environment's program, such as a host's run token. It
	// is set on the process alone, never written into the environment's files.
	Env map[string]string `json:"env"`
	// PreparedWorkspace is where, in the environment, a checkout of Ref already is, on a volume
	// its template mounts, so no workspace bundle goes in: the run works in that checkout.
	PreparedWorkspace string `json:"preparedWorkspace"`
	// Prepare is a command the environment's program runs in the prepared workspace before the
	// run, such as one that installs what the checkout's tests need.
	Prepare []string `json:"prepare"`
}

// credentialOptions names a model key the egress gateway injects, and the URI the cluster's
// credential provider resolves it from: by whose it is and what kind (provider, auth), or in full
// (host, header, prefix, and the env its client reads, if any), for a host whose keys aren't one
// of substrate's kinds.
type credentialOptions struct {
	Provider string `json:"provider"`
	Auth     string `json:"auth"`
	Host     string `json:"host"`
	Header   string `json:"header"`
	Prefix   string `json:"prefix"`
	Env      string `json:"env"`
	URI      string `json:"uri"`
}

// errCredentialHalfNamed is a credential named neither by kind nor in full.
var errCredentialHalfNamed = errors.New("names the host and header the gateway injects into, with the env its client reads, or a provider and auth, not some of them")

// credential is the credential named, without its URI.
func (c credentialOptions) credential() (substrate.Credential, error) {
	byKind := c.Provider != "" || c.Auth != ""
	inFull := c.Host != "" || c.Header != "" || c.Prefix != "" || c.Env != ""
	// A client that sends the header itself, as git does from its config, reads no variable.
	if byKind == inFull || (inFull && (c.Host == "" || c.Header == "")) {
		return substrate.Credential{}, errCredentialHalfNamed
	}
	if inFull {
		return substrate.Credential{Host: c.Host, Header: c.Header, Prefix: c.Prefix, Env: c.Env}, nil
	}
	return substrate.CredentialFor(c.Provider, c.Auth)
}

// options is a decoded substrate backend.
type options struct {
	codex  *codexSecret
	client substrate.Options
	egress substrate.Egress
	// policy is the layer beneath a run's own.
	policy *api.NativeSandboxPolicy
	// runEgress is every host policy names, all that a run's may add to egress.
	runEgress substrate.Egress
	command   []string
	// environment is the run's environment ID; empty names it after the run.
	environment string
	// keep runs in environment as the caller keeps it, opening it and leaving it running.
	keep bool
	// ref is the commit the run starts from; empty starts it from the caller's checkout.
	ref string
	// maxLifetime is the longest a run may last, after which its environment may be swept.
	maxLifetime time.Duration
	// env is the run's own variables for the environment's program.
	env map[string]string
	// branch is the branch the run's commits come back on; empty names it after the run.
	branch string
	// prepared is where the environment's checkout of ref already is; empty bundles the
	// workspace into the environment.
	prepared string
	// prepare runs in the prepared checkout before the run.
	prepare []string
}

// egressFor is what the environment of a run of spec reaches: the backend's egress, and the hosts
// the run's sandbox policy allows once merged over the backend's. Anyone who writes a preset or a
// prompt can ask, so a host the backend names nowhere refuses the run.
func (o options) egressFor(spec api.Spec) (substrate.Egress, error) {
	const field = "sandbox.policy.network.allowedDomains"
	beneath := api.SandboxRef{Mode: api.SandboxSubstrate, Policy: o.policy}
	if spec.Sandbox != nil {
		// A run that selected its backend by name states no mode, and only like modes merge.
		ref := *spec.Sandbox
		ref.Mode = api.SandboxSubstrate
		spec.Sandbox = &ref
	}
	merged := api.Spec{Sandbox: &beneath}.Merge(spec).Sandbox
	if merged.Policy == nil || merged.Policy.Network == nil {
		return o.egress, nil
	}
	within, bounded, err := runBound(spec.Sandbox)
	if err != nil {
		return substrate.Egress{}, err
	}
	egress := o.egress
	egress.Passthrough, egress.HTTP = slices.Clone(egress.Passthrough), slices.Clone(egress.HTTP)
	for _, domain := range merged.Policy.Network.AllowedDomains {
		var asked substrate.Egress
		if err := addEgress(&asked, domain); err != nil {
			return substrate.Egress{}, fmt.Errorf("the run's %s %q: %w", field, domain, err)
		}
		switch {
		case reaches(egress, asked):
		case o.keep:
			return substrate.Egress{}, fmt.Errorf("the run's %s %q can't be added to kept environment %s, whose egress was set when it was created", field, domain, o.environment)
		case !reaches(o.runEgress, asked):
			return substrate.Egress{}, fmt.Errorf("the run's %s asks for %q, which neither the backend's egress nor its policy lists", field, domain)
		case bounded && !reaches(within, asked):
			return substrate.Egress{}, fmt.Errorf("the backend's policy allows %q, which the run's sandbox.policy.network.$within does not list; state %s to choose among the backend's", domain, field)
		default:
			egress.Passthrough = append(egress.Passthrough, asked.Passthrough...)
			egress.HTTP = append(egress.HTTP, asked.HTTP...)
		}
	}
	return egress, nil
}

// runBound is the hosts the run's own $within lets its list name, and whether it has one. It is
// compared as hosts, since it bounds the hosts the backend's policy gives the run too.
func runBound(ref *api.SandboxRef) (within substrate.Egress, bounded bool, err error) {
	if ref == nil || ref.Policy == nil || ref.Policy.Network == nil {
		return within, false, nil
	}
	domains, bounded := ref.Policy.Network.Within["allowedDomains"]
	for _, domain := range domains {
		if err := addEgress(&within, domain); err != nil {
			return within, bounded, fmt.Errorf("the run's sandbox.policy.network.$within.allowedDomains %q: %w", domain, err)
		}
	}
	return within, bounded, nil
}

// reaches reports whether egress lets an environment reach all that asked does. A host a
// credential is put into is reached over TLS on 443.
func reaches(egress, asked substrate.Egress) bool {
	for _, host := range asked.Passthrough {
		if !slices.Contains(egress.Passthrough, host) && !(host.Port == 443 &&
			slices.ContainsFunc(egress.Credentials, func(c substrate.Credential) bool { return c.Host == host.Host })) {
			return false
		}
	}
	for _, host := range asked.HTTP {
		if !slices.Contains(egress.HTTP, host) {
			return false
		}
	}
	return true
}

// defaultMaxLifetime is a backend's maxLifetime when it sets none.
const defaultMaxLifetime = 24 * time.Hour

// environmentID is the form of an environment's ID, which substrate names its actor by.
var environmentID = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)

// runTask is the program the environment runs by default: captain's own side of a whole run.
var runTask = []string{"captain", "sandbox", "substrate", "run-task"}

// decodeOptions decodes cfg's options, refusing an unknown key, a missing required one and a
// credential the egress gateway can't inject. Each error names the backend.
func decodeOptions(cfg api.SandboxConfig) (options, error) {
	decoded, err := decode(cfg.Options)
	if err != nil {
		return options{}, fmt.Errorf("sandbox backend %q: %w", cfg.Name, err)
	}
	return decoded, nil
}

// ClientOptions are how the backend cfg selects reaches its substrate.
func ClientOptions(cfg api.SandboxConfig) (substrate.Options, error) {
	decoded, err := decodeOptions(cfg)
	if err != nil {
		return substrate.Options{}, err
	}
	return decoded.client, nil
}

func decode(raw map[string]any) (options, error) {
	if err := knownKeys(raw); err != nil {
		return options{}, err
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return options{}, err
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var in backendOptions
	if err := decoder.Decode(&in); err != nil {
		return options{}, err
	}
	switch {
	case in.EnvAPI == "":
		return options{}, errors.New("envAPI is required")
	case in.Control == "":
		return options{}, errors.New("control is required")
	case in.Template == "":
		return options{}, errors.New("template is required: it names the image template, registered with ate-env manifest template --rootfs-image, that the run's environment is created from")
	case (in.ClientCert == "") != (in.ClientKey == ""):
		return options{}, errors.New("clientCert and clientKey go together")
	case in.Command != nil && len(*in.Command) == 0:
		return options{}, errors.New("command, when set, names the program the environment runs")
	case in.Environment != "" && !environmentID.MatchString(in.Environment):
		return options{}, fmt.Errorf("environment %q must be lowercase letters, digits and '-', starting with a letter", in.Environment)
	case in.KeepEnvironment && in.Environment == "":
		return options{}, errors.New("keepEnvironment names no environment: set environment to the one the caller keeps")
	case in.PreparedWorkspace != "" && in.Ref == "":
		return options{}, errors.New("preparedWorkspace needs ref: the prepared checkout is of a commit, so the caller's uncommitted work can't reach it")
	case in.PreparedWorkspace != "" && !path.IsAbs(in.PreparedWorkspace):
		return options{}, fmt.Errorf("preparedWorkspace %q must be an absolute path in the environment", in.PreparedWorkspace)
	case len(in.Prepare) > 0 && in.PreparedWorkspace == "":
		return options{}, errors.New("prepare runs in the prepared workspace, which preparedWorkspace names")
	}
	maxLifetime := defaultMaxLifetime
	if in.MaxLifetime != "" {
		var err error
		if maxLifetime, err = time.ParseDuration(in.MaxLifetime); err != nil {
			return options{}, fmt.Errorf("maxLifetime %q: %w", in.MaxLifetime, err)
		}
		if maxLifetime <= 0 {
			return options{}, fmt.Errorf("maxLifetime must be positive, got %q", in.MaxLifetime)
		}
	}
	out := options{
		client: substrate.Options{
			EnvAPI: in.EnvAPI, Control: in.Control, ControlTokenFile: in.TokenFile, CAFile: in.CAFile,
			ClientCertFile: in.ClientCert, ClientKeyFile: in.ClientKey, Atespace: in.Atespace,
			Template: in.Template, TrustBundle: in.TrustBundle,
		},
		command:     runTask,
		environment: in.Environment,
		keep:        in.KeepEnvironment,
		ref:         in.Ref,
		maxLifetime: maxLifetime,
		env:         in.Env,
		branch:      in.Branch,
		prepared:    in.PreparedWorkspace,
		prepare:     in.Prepare,
	}
	if out.client.Atespace == "" {
		out.client.Atespace = "ate-env"
	}
	if in.Command != nil {
		out.command = *in.Command
	}
	for _, entry := range in.Egress {
		if err := addEgress(&out.egress, entry); err != nil {
			return options{}, fmt.Errorf("egress %q: %w", entry, err)
		}
	}
	if err := out.configurePolicy(in.Policy); err != nil {
		return options{}, err
	}
	for i, named := range in.Credentials {
		credential, err := named.credential()
		if errors.Is(err, errCredentialHalfNamed) {
			return options{}, fmt.Errorf("credentials[%d] %w", i, err)
		}
		if err != nil {
			return options{}, fmt.Errorf("credentials[%d]: %w", i, err)
		}
		if named.URI == "" {
			return options{}, fmt.Errorf("credentials[%d] (%s %s) needs the uri the egress gateway resolves its key from", i, named.Provider, named.Auth)
		}
		credential.URI = named.URI
		out.egress.Credentials = append(out.egress.Credentials, credential)
	}
	if err := out.configureCodex(in); err != nil {
		return options{}, err
	}
	return out, nil
}

// configurePolicy takes the backend's own policy, the lowest layer of its runs'.
func (o *options) configurePolicy(policy *api.NativeSandboxPolicy) error {
	if policy == nil {
		return nil
	}
	if err := (api.SandboxRef{Mode: api.SandboxSubstrate, Policy: policy}).Validate(); err != nil {
		return err
	}
	o.policy = policy
	if policy.Network == nil {
		return nil
	}
	if len(policy.Network.Patch) > 0 {
		return errors.New("policy.network.$patch has no layer beneath the backend's to apply to; egress lists what every run reaches")
	}
	for _, named := range []struct {
		key   string
		hosts []string
	}{
		{"policy.network.allowedDomains", policy.Network.AllowedDomains},
		{"policy.network.$within.allowedDomains", policy.Network.Within["allowedDomains"]},
	} {
		for _, entry := range named.hosts {
			var host substrate.Egress
			if err := addEgress(&host, entry); err != nil {
				return fmt.Errorf("%s %q: %w", named.key, entry, err)
			}
			if !reaches(o.runEgress, host) {
				o.runEgress.Passthrough = append(o.runEgress.Passthrough, host.Passthrough...)
				o.runEgress.HTTP = append(o.runEgress.HTTP, host.HTTP...)
			}
		}
	}
	return nil
}

// addEgress adds what entry lets the environment reach: a host over TLS on 443, host:port over
// TLS on that port, or http://host[:port] in cleartext, on 80 unless it names a port. TLS passes
// through the egress gateway undecrypted.
func addEgress(egress *substrate.Egress, entry string) error {
	rest, cleartext := strings.CutPrefix(entry, "http://")
	if !cleartext && strings.Contains(entry, "://") {
		return errors.New("a host, host:port, or http://host[:port]")
	}
	port := 443
	if cleartext {
		port = 80
	}
	host := strings.TrimSuffix(rest, "/")
	if name, number, ok := strings.Cut(host, ":"); ok {
		parsed, err := strconv.Atoi(number)
		if err != nil {
			return errors.New("the port must be a number")
		}
		host, port = name, parsed
	}
	if cleartext {
		egress.HTTP = append(egress.HTTP, substrate.HostPort{Host: host, Port: port})
	} else {
		egress.Passthrough = append(egress.Passthrough, substrate.HostPort{Host: host, Port: port})
	}
	return nil
}

// knownKeys refuses a key the options don't have. JSON matches keys to fields regardless of
// case, which would take a misspelt key for the right one.
func knownKeys(raw map[string]any) error {
	if err := keysOf(raw, reflect.TypeFor[backendOptions](), ""); err != nil {
		return err
	}
	credentials, _ := raw["credentials"].([]any)
	for i, credential := range credentials {
		if named, ok := credential.(map[string]any); ok {
			if err := keysOf(named, reflect.TypeFor[credentialOptions](), fmt.Sprintf("credentials[%d].", i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func keysOf(raw map[string]any, of reflect.Type, prefix string) error {
	known := map[string]bool{}
	for field := range of.Fields() {
		known[field.Tag.Get("json")] = true
	}
	for _, key := range slices.Sorted(maps.Keys(raw)) {
		if !known[key] {
			return fmt.Errorf("unknown option %q", prefix+key)
		}
	}
	return nil
}
