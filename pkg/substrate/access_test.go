// Specs for granting a member a role on the client's atespace, against an in-process Substrate:
// creating the atespace's policy, adding to the one it has without dropping anyone, and no-ops.
package substrate_test

import (
	"testing"

	ateapipb "github.com/flanksource/captain/pkg/substrate/internal/ateapi"
	"github.com/flanksource/captain/pkg/substrate/substratetest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const alice = "user:system:serviceaccount:gavel:captain-alice"

func TestGrantCreatesTheAtespacesPolicyWhenItHasNone(t *testing.T) {
	server := substratetest.Start(t)

	granted, err := dial(t, server).Grant(testContext(t), "editor", alice)
	require.NoError(t, err)
	assert.True(t, granted)

	policy, ok := server.AccessPolicy("ate-env")
	require.True(t, ok)
	assert.Equal(t, []*ateapipb.Binding{{Role: "editor", Members: []string{alice}}}, policy.GetBindings())
}

func TestGrantAddsToTheAtespacesPolicyKeepingEveryoneElse(t *testing.T) {
	server := substratetest.Start(t)
	server.SetAccessPolicy("ate-env", []*ateapipb.Binding{
		{Role: "owner", Members: []string{"user:system:serviceaccount:ate-env:default"}},
		{Role: "editor", Members: []string{"user:system:serviceaccount:gavel:gavel-beta"}},
	})

	granted, err := dial(t, server).Grant(testContext(t), "editor", alice)
	require.NoError(t, err)
	assert.True(t, granted)

	policy, _ := server.AccessPolicy("ate-env")
	assert.Equal(t, []*ateapipb.Binding{
		{Role: "owner", Members: []string{"user:system:serviceaccount:ate-env:default"}},
		{Role: "editor", Members: []string{"user:system:serviceaccount:gavel:gavel-beta", alice}},
	}, policy.GetBindings())
}

func TestGrantAddsTheRolesBindingWhenThePolicyHasNoneForIt(t *testing.T) {
	server := substratetest.Start(t)
	server.SetAccessPolicy("ate-env", []*ateapipb.Binding{{Role: "owner", Members: []string{"user:system:serviceaccount:ate-env:default"}}})

	_, err := dial(t, server).Grant(testContext(t), "editor", alice)
	require.NoError(t, err)

	policy, _ := server.AccessPolicy("ate-env")
	assert.Equal(t, []*ateapipb.Binding{
		{Role: "owner", Members: []string{"user:system:serviceaccount:ate-env:default"}},
		{Role: "editor", Members: []string{alice}},
	}, policy.GetBindings())
}

func TestGrantLeavesAPolicyThatAlreadyGrantsTheRoleAsItIs(t *testing.T) {
	server := substratetest.Start(t)
	server.SetAccessPolicy("ate-env", []*ateapipb.Binding{{Role: "editor", Members: []string{alice}}})
	before, _ := server.AccessPolicy("ate-env")

	granted, err := dial(t, server).Grant(testContext(t), "editor", alice)
	require.NoError(t, err)
	assert.False(t, granted)

	after, _ := server.AccessPolicy("ate-env")
	assert.Equal(t, before.GetMetadata().GetVersion(), after.GetMetadata().GetVersion(), "an unchanged policy is not written")
}
