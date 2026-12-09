// Tests `captain sandbox substrate configure`'s own decisions: which service account a person
// gets, how an enrolled backend's entry is written, and that its credentials are owner-only.
package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/substrate/enroll"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var aliceFiles = substrateFiles{
	Cert: "/home/alice/.captain/substrate/remote/tls.crt", Key: "/home/alice/.captain/substrate/remote/tls.key",
	Token: "/home/alice/.captain/substrate/remote/token",
}

func TestEachMachineAPersonEnrollsGetsItsOwnServiceAccount(t *testing.T) {
	laptop := serviceAccountFor("alice", "laptop")
	assert.Regexp(t, `^captain-alice-[0-9a-f]{8}$`, laptop)
	assert.Equal(t, laptop, serviceAccountFor("alice", "laptop"), "rerunning on the machine reuses its account")
	assert.NotEqual(t, laptop, serviceAccountFor("alice", "desktop"))
	assert.NotEqual(t, laptop, serviceAccountFor("bob", "laptop"))
	assert.Regexp(t, `^captain-alice-smith-[0-9a-f]{8}$`, serviceAccountFor("Alice.Smith", "laptop"))
	assert.Regexp(t, `^captain-a-b-[0-9a-f]{8}$`, serviceAccountFor("a__b", "laptop"))
}

func TestGrantAsNamesAServiceAccountByNamespaceAndName(t *testing.T) {
	ref, err := parseServiceAccountRef("ate-env/default")
	require.NoError(t, err)
	assert.Equal(t, &enroll.ServiceAccountRef{Namespace: "ate-env", Name: "default"}, ref)

	for _, bad := range []string{"default", "ate-env/", "/default", "a/b/c"} {
		_, err := parseServiceAccountRef(bad)
		assert.Error(t, err, bad)
	}
}

func TestEnrollingAnExistingBackendSwapsOnlyItsCredentials(t *testing.T) {
	existing := &captainconfig.SandboxBackend{Kind: "substrate", Options: map[string]any{
		"envAPI": "substrate-env.example:443", "control": "substrate-api.example:443", "template": "gavel-runner",
		"clientCert": "/old/tls.crt", "clientKey": "/old/tls.key", "tokenFile": "/old/token",
		"egress": []any{"registry.npmjs.org"}, "env": map[string]any{"CLAUDE_CODE_OAUTH_TOKEN": "kept"},
	}}

	enrolled, err := enrolledBackend(existing, SubstrateConfigureOptions{}, aliceFiles)
	require.NoError(t, err)
	assert.Equal(t, captainconfig.SandboxBackend{Kind: "substrate", Options: map[string]any{
		"envAPI": "substrate-env.example:443", "control": "substrate-api.example:443", "template": "gavel-runner",
		"clientCert": aliceFiles.Cert, "clientKey": aliceFiles.Key, "tokenFile": aliceFiles.Token,
		"egress": []any{"registry.npmjs.org"}, "env": map[string]any{"CLAUDE_CODE_OAUTH_TOKEN": "kept"},
	}}, enrolled)
	assert.Equal(t, "/old/tls.crt", existing.Options["clientCert"], "the loaded entry isn't changed in place")
}

func TestEnrollingABackendTakesTheEndpointsAndTemplateGiven(t *testing.T) {
	existing := &captainconfig.SandboxBackend{Kind: "substrate", Options: map[string]any{
		"envAPI": "old-env:443", "control": "old-api:443", "template": "gavel-runner",
	}}

	enrolled, err := enrolledBackend(existing, SubstrateConfigureOptions{
		EnvAPI: "substrate-env.example:443", Control: "substrate-api.example:443", Template: "captain-runner", Atespace: "ate-captain",
	}, aliceFiles)
	require.NoError(t, err)
	assert.Equal(t, "substrate-env.example:443", enrolled.Options["envAPI"])
	assert.Equal(t, "substrate-api.example:443", enrolled.Options["control"])
	assert.Equal(t, "captain-runner", enrolled.Options["template"])
	assert.Equal(t, "ate-captain", enrolled.Options["atespace"])
}

func TestANewBackendNeedsItsEndpointsAndTemplate(t *testing.T) {
	_, err := enrolledBackend(nil, SubstrateConfigureOptions{Backend: "remote", EnvAPI: "substrate-env.example:443"}, aliceFiles)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--control")
	assert.Contains(t, err.Error(), "--template")

	enrolled, err := enrolledBackend(nil, SubstrateConfigureOptions{
		Backend: "remote", EnvAPI: "substrate-env.example:443", Control: "substrate-api.example:443", Template: "gavel-runner",
	}, aliceFiles)
	require.NoError(t, err)
	assert.Equal(t, captainconfig.SandboxBackend{Kind: "substrate", Options: map[string]any{
		"envAPI": "substrate-env.example:443", "control": "substrate-api.example:443", "template": "gavel-runner",
		"clientCert": aliceFiles.Cert, "clientKey": aliceFiles.Key, "tokenFile": aliceFiles.Token,
	}}, enrolled)
}

func TestOnlyASubstrateBackendIsEnrolled(t *testing.T) {
	_, err := enrolledBackend(&captainconfig.SandboxBackend{Kind: "git-agent"}, SubstrateConfigureOptions{Backend: "agents"}, aliceFiles)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"agents" is a git-agent backend`)
}

func TestCredentialFilesAreOwnerOnlyEvenWhenTheyWereNot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "tls.key")
	require.NoError(t, os.WriteFile(path, []byte("old"), 0o644))

	require.NoError(t, writePrivate(path, []byte("new")))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "new", string(data))
	entries, err := os.ReadDir(filepath.Dir(path))
	require.NoError(t, err)
	assert.Len(t, entries, 1, "no temporary file is left behind")
}
