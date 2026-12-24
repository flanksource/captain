package substraterun

import (
	"cmp"
	"fmt"
	"net/url"
	"path"
	"slices"
	"strings"

	"github.com/flanksource/captain/pkg/substrate"
)

const GavelTrustBundle = "/run/ate/egress-trust-bundle/trust-bundle.pem"

// ValidateCredentialURI checks the reference only. The provider resolves it at run time.
func ValidateCredentialURI(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "ate-secret" || u.Hostname() == "" || u.User != nil || u.Port() != "" ||
		strings.Trim(u.Path, "/") == "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(raw, " \t\r\n") {
		return fmt.Errorf("expected an ate-secret://provider/path credential reference")
	}
	return nil
}

func validateTrustBundle(bundle string) error {
	if bundle != "" && !path.IsAbs(bundle) {
		return fmt.Errorf("trustBundle must be an absolute path inside the environment")
	}
	return nil
}

func validateReferences(o options) error {
	for i, credential := range o.egress.Credentials {
		if err := ValidateCredentialURI(credential.URI); err != nil {
			return fmt.Errorf("credentials[%d]: %w", i, err)
		}
	}
	return nil
}

func checkModelAccess(o options, record func(string, string, error)) {
	var models, hosts []string
	if o.codex != nil {
		models = append(models, "Codex auth.json")
	}
	for _, c := range o.egress.Credentials {
		hosts = append(hosts, c.Host)
		models = append(models, cmp.Or(c.Env, c.Host))
	}
	if len(models) == 0 {
		record("Model credentials", "", fmt.Errorf("no model credential configured; use configure --model-only -i"))
	} else {
		record("Model credentials", strings.Join(models, ", "), validateReferences(o))
	}
	if len(o.egress.Credentials) > 0 || o.client.TrustBundle != "" {
		if o.client.TrustBundle == "" {
			record("Trust bundle", "", fmt.Errorf("set --trust-bundle to the gateway CA path in the environment"))
		} else {
			record("Trust bundle", o.client.TrustBundle, validateTrustBundle(o.client.TrustBundle))
		}
	}
	hosts = append(hosts, hostPorts(o.egress)...)
	slices.Sort(hosts)
	if len(hosts) == 0 {
		record("Egress", "", fmt.Errorf("all destinations denied; a credential enables its model host"))
	} else {
		record("Egress", strings.Join(slices.Compact(hosts), ", "), o.egress.Validate(o.client.Atespace))
	}
	if runs := hostPorts(o.runEgress); len(runs) > 0 {
		record("Run egress", strings.Join(runs, ", "), o.runEgress.Validate(o.client.Atespace))
	}
}

// hostPorts are the hosts egress reaches without a credential, sorted.
func hostPorts(egress substrate.Egress) []string {
	var hosts []string
	for _, h := range egress.Passthrough {
		hosts = append(hosts, fmt.Sprintf("%s:%d", h.Host, h.Port))
	}
	for _, h := range egress.HTTP {
		hosts = append(hosts, fmt.Sprintf("http://%s:%d", h.Host, h.Port))
	}
	slices.Sort(hosts)
	return hosts
}

// ValidateModelAccess checks the backend before configure writes any files or enrolls a machine.
func ValidateModelAccess(raw map[string]any) error {
	o, err := decode(raw)
	if err != nil {
		return err
	}
	if err := validateTrustBundle(o.client.TrustBundle); err != nil {
		return err
	}
	if err := validateReferences(o); err != nil {
		return err
	}
	return o.egress.Validate(o.client.Atespace)
}
