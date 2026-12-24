// Tests the hosts a run asks to reach beyond its backend's egress: those the backend lists in
// runEgress reach the environment's egress policy, and any other refuses the run.
package substraterun

import (
	"testing"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/promptrun"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func asking(domains ...string) *api.NativeSandboxPolicy {
	return &api.NativeSandboxPolicy{Network: &api.SandboxNetworkPolicy{AllowedDomains: domains}}
}

func TestARunReachesTheHostsItAsksForThatItsBackendLists(t *testing.T) {
	f := newFixture(t)
	f.config.Options["egress"] = []any{"registry.npmjs.org"}
	f.config.Options["runEgress"] = []any{"proxy.golang.org", "http://cache.example:8080", "sum.golang.org"}
	in := f.input("fix the build")
	in.Resolved.Spec.Sandbox.Policy = asking("proxy.golang.org", "registry.npmjs.org", "http://cache.example:8080")
	var tls, cleartext []string
	in.OnEnvironmentEvent = func(event promptrun.EnvironmentEvent) {
		if event.Kind != "created" {
			return
		}
		policy, ok := f.server.Policy("ate-env", event.Data["environment"].(string))
		assert.True(t, ok)
		for _, rule := range policy.GetRules() {
			tls = append(tls, rule.GetTlsPassthrough().GetHostnames()...)
			cleartext = append(cleartext, rule.GetHttp().GetHostnames()...)
		}
	}

	_, err := promptrun.Run(t.Context(), in)
	require.NoError(t, err, environmentLog(err))
	assert.ElementsMatch(t, []string{"registry.npmjs.org", "proxy.golang.org"}, tls, "a listed host the run didn't ask for stays denied")
	assert.Equal(t, []string{"cache.example"}, cleartext)
}

func TestARunIsRefusedAHostItsBackendDoesNotAllow(t *testing.T) {
	for name, tc := range map[string]struct {
		options map[string]any
		domain  string
		want    string
	}{
		"an unlisted host": {map[string]any{"runEgress": []any{"proxy.golang.org"}}, "files.example",
			`sandbox backend "test-substrate": the run's sandbox.policy.network.allowedDomains asks for "files.example", which neither the backend's egress nor its runEgress lists`},
		"another port of a listed host": {map[string]any{"runEgress": []any{"proxy.golang.org"}}, "proxy.golang.org:8443",
			`asks for "proxy.golang.org:8443", which neither`},
		"a listed host in cleartext": {map[string]any{"runEgress": []any{"proxy.golang.org"}}, "http://proxy.golang.org:443",
			`asks for "http://proxy.golang.org:443", which neither`},
		"a malformed host": {nil, "ftp://files.example",
			`sandbox.policy.network.allowedDomains "ftp://files.example": a host, host:port, or http://host[:port]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			for key, value := range tc.options {
				f.config.Options[key] = value
			}
			in := f.input("fix the build")
			in.Resolved.Spec.Sandbox.Policy = asking(tc.domain)

			_, err := promptrun.Run(t.Context(), in)
			require.ErrorContains(t, err, tc.want)
			assert.Empty(t, f.server.Deleted(), "it is refused before an environment is created")
		})
	}
}

func TestARunInAKeptEnvironmentCannotAskForMoreHosts(t *testing.T) {
	options, err := decodeOptions(backend(map[string]any{
		"environment": "gavel-kept", "keepEnvironment": true,
		"egress": []any{"registry.npmjs.org"}, "runEgress": []any{"proxy.golang.org"},
	}))
	require.NoError(t, err)

	egress, err := options.egressFor(&api.SandboxRef{Mode: api.SandboxSubstrate, Policy: asking("registry.npmjs.org")})
	require.NoError(t, err, "it already reaches the backend's own hosts")
	assert.Equal(t, options.egress, egress)

	_, err = options.egressFor(&api.SandboxRef{Mode: api.SandboxSubstrate, Policy: asking("proxy.golang.org")})
	assert.ErrorContains(t, err, `"proxy.golang.org" can't be added to kept environment gavel-kept, whose egress was set when it was created`)
}

func TestARunMayNameAHostACredentialIsPutInto(t *testing.T) {
	options, err := decodeOptions(backend(map[string]any{"credentials": []any{map[string]any{
		"host": "github.com", "header": "Authorization", "prefix": "Basic ", "uri": "ate-secret://gavel/beta/run-1/github",
	}}}))
	require.NoError(t, err)
	egress, err := options.egressFor(&api.SandboxRef{Mode: api.SandboxSubstrate, Policy: asking("github.com")})
	require.NoError(t, err)
	assert.Equal(t, options.egress, egress)
}

func TestARunEgressMistakeNamesItsKey(t *testing.T) {
	_, err := decodeOptions(backend(map[string]any{"runEgress": []any{"git.example:http"}}))
	assert.EqualError(t, err, `sandbox backend "beta-substrate": runEgress "git.example:http": the port must be a number`)
}
