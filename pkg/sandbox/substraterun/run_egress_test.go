// Tests the hosts a run reaches beyond its backend's egress: those its sandbox policy allows once
// merged over the backend's own. A host the backend names nowhere refuses the run.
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

// marked is asking with the merge markers of its allowedDomains.
func marked(patch api.ListPatch, within []string, domains ...string) *api.NativeSandboxPolicy {
	policy := asking(domains...)
	if patch != "" {
		policy.Network.Patch = map[string]api.ListPatch{"allowedDomains": patch}
	}
	if within != nil {
		policy.Network.Within = map[string][]string{"allowedDomains": within}
	}
	return policy
}

func onSubstrate(policy *api.NativeSandboxPolicy) api.Spec {
	return api.Spec{Sandbox: &api.SandboxRef{Mode: api.SandboxSubstrate, Policy: policy}}
}

// policyOf is a backend's policy option: the hosts runs get, and those they may ask for.
func policyOf(allowed, within []any) map[string]any {
	network := map[string]any{}
	if allowed != nil {
		network["allowedDomains"] = allowed
	}
	if within != nil {
		network["$within"] = map[string]any{"allowedDomains": within}
	}
	return map[string]any{"network": network}
}

func TestARunReachesTheHostsItAsksForThatItsBackendLists(t *testing.T) {
	f := newFixture(t)
	f.config.Options["egress"] = []any{"registry.npmjs.org"}
	f.config.Options["policy"] = policyOf(nil, []any{"proxy.golang.org", "http://cache.example:8080", "sum.golang.org"})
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

func TestARunsHostsMergeOverItsBackends(t *testing.T) {
	options, err := decodeOptions(backend(map[string]any{
		"egress": []any{"always.example"},
		"policy": policyOf([]any{"default.example"}, []any{"default.example", "extra.example"}),
	}))
	require.NoError(t, err)
	cleared := onSubstrate(asking())
	cleared.Explicit = api.FieldPresence{"/sandbox/policy/network/allowedDomains": true}
	byName := onSubstrate(asking("extra.example"))
	byName.Sandbox.Mode = ""
	for name, tc := range map[string]struct {
		spec api.Spec
		want []string
	}{
		"no policy gets the backend's":            {onSubstrate(nil), []string{"always.example:443", "default.example:443"}},
		"a list replaces the backend's":           {onSubstrate(asking("extra.example")), []string{"always.example:443", "extra.example:443"}},
		"an appended list adds to it":             {onSubstrate(marked(api.ListPatchAppend, nil, "extra.example")), []string{"always.example:443", "default.example:443", "extra.example:443"}},
		"a default list gives way to it":          {onSubstrate(marked(api.ListPatchDefault, nil, "extra.example")), []string{"always.example:443", "default.example:443"}},
		"an authored empty list clears it":        {cleared, []string{"always.example:443"}},
		"a backend selected by name is the same":  {byName, []string{"always.example:443", "extra.example:443"}},
		"a run's own bound can hold its own list": {onSubstrate(marked("", []string{"extra.example"}, "extra.example")), []string{"always.example:443", "extra.example:443"}},
	} {
		t.Run(name, func(t *testing.T) {
			egress, err := options.egressFor(tc.spec)
			require.NoError(t, err)
			assert.Equal(t, tc.want, hostPorts(egress))
		})
	}

	_, err = options.egressFor(onSubstrate(marked("", []string{"extra.example"})))
	assert.ErrorContains(t, err, `the backend's policy allows "default.example", which the run's sandbox.policy.network.$within does not list`)
}

func TestARunIsRefusedAHostItsBackendDoesNotAllow(t *testing.T) {
	listed := map[string]any{"policy": policyOf(nil, []any{"proxy.golang.org"})}
	for name, tc := range map[string]struct {
		options map[string]any
		policy  *api.NativeSandboxPolicy
		want    string
	}{
		"an unlisted host": {listed, asking("files.example"),
			`sandbox backend "test-substrate": the run's sandbox.policy.network.allowedDomains asks for "files.example", which neither the backend's egress nor its policy lists`},
		"an appended unlisted host": {listed, marked(api.ListPatchAppend, nil, "files.example"), `asks for "files.example", which neither`},
		"a host the run's own bound lists": {listed, marked("", []string{"files.example"}, "files.example"),
			`asks for "files.example", which neither`},
		"a host beyond a backend's list with no bound": {map[string]any{"policy": policyOf([]any{"proxy.golang.org"}, nil)}, asking("files.example"),
			`asks for "files.example", which neither`},
		"any host of a backend without a policy": {nil, asking("files.example"), `asks for "files.example", which neither`},
		"another port of a listed host":          {listed, asking("proxy.golang.org:8443"), `asks for "proxy.golang.org:8443", which neither`},
		"a listed host in cleartext":             {listed, asking("http://proxy.golang.org:443"), `asks for "http://proxy.golang.org:443", which neither`},
		"a malformed host": {nil, asking("ftp://files.example"),
			`sandbox.policy.network.allowedDomains "ftp://files.example": a host, host:port, or http://host[:port]`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			for key, value := range tc.options {
				f.config.Options[key] = value
			}
			in := f.input("fix the build")
			in.Resolved.Spec.Sandbox.Policy = tc.policy

			_, err := promptrun.Run(t.Context(), in)
			require.ErrorContains(t, err, tc.want)
			assert.Empty(t, f.server.Deleted(), "it is refused before an environment is created")
		})
	}
}

func TestARunInAKeptEnvironmentCannotAskForMoreHosts(t *testing.T) {
	options, err := decodeOptions(backend(map[string]any{
		"environment": "gavel-kept", "keepEnvironment": true,
		"egress": []any{"registry.npmjs.org"}, "policy": policyOf(nil, []any{"proxy.golang.org"}),
	}))
	require.NoError(t, err)

	egress, err := options.egressFor(onSubstrate(asking("registry.npmjs.org")))
	require.NoError(t, err, "it already reaches the backend's own hosts")
	assert.Equal(t, options.egress, egress)

	_, err = options.egressFor(onSubstrate(asking("proxy.golang.org")))
	assert.ErrorContains(t, err, `"proxy.golang.org" can't be added to kept environment gavel-kept, whose egress was set when it was created`)
}

func TestARunMayNameAHostACredentialIsPutInto(t *testing.T) {
	options, err := decodeOptions(backend(map[string]any{"credentials": []any{map[string]any{
		"host": "github.com", "header": "Authorization", "prefix": "Basic ", "uri": "ate-secret://gavel/beta/run-1/github",
	}}}))
	require.NoError(t, err)
	egress, err := options.egressFor(onSubstrate(asking("github.com")))
	require.NoError(t, err)
	assert.Equal(t, options.egress, egress)
}

func TestABackendPolicyMistakeNamesItsKey(t *testing.T) {
	for name, tc := range map[string]struct {
		policy map[string]any
		want   string
	}{
		"a malformed host":         {policyOf([]any{"git.example:http"}, nil), `policy.network.allowedDomains "git.example:http": the port must be a number`},
		"a malformed bound":        {policyOf(nil, []any{"git.example:http"}), `policy.network.$within.allowedDomains "git.example:http": the port must be a number`},
		"a host outside its bound": {policyOf([]any{"a.example"}, []any{"b.example"}), `sandbox policy network.allowedDomains names "a.example", which its $within does not list`},
		"a patch of nothing": {map[string]any{"network": map[string]any{"$patch": map[string]any{"allowedDomains": "append"}}},
			`policy.network.$patch has no layer beneath the backend's to apply to; egress lists what every run reaches`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := decodeOptions(backend(map[string]any{"policy": tc.policy}))
			assert.EqualError(t, err, `sandbox backend "beta-substrate": `+tc.want)
		})
	}
	_, err := decodeOptions(backend(map[string]any{"policy": map[string]any{"filesystem": map[string]any{"access": "read-only"}}}))
	assert.ErrorContains(t, err, "takes only network.allowedDomains")
}
