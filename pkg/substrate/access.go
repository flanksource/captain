// Grants a member a role on the client's atespace through its access policy, which Substrate
// replaces whole: the policy is read, the member added, and written back under its version.
package substrate

import (
	"context"
	"fmt"
	"slices"
	"strings"

	ateapipb "github.com/flanksource/captain/pkg/substrate/internal/ateapi"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ServiceAccountMember is how Substrate names a Kubernetes service account in a role binding.
func ServiceAccountMember(namespace, name string) string {
	return "user:system:serviceaccount:" + namespace + ":" + name
}

// OwnerServiceAccounts lists direct owner bindings and reports any unreadable scopes.
func (c *Client) OwnerServiceAccounts(ctx context.Context) (accounts, unreadable []string, err error) {
	add := func(scope string, policy *ateapipb.AccessPolicy, err error) error {
		switch status.Code(err) {
		case codes.NotFound:
			return nil
		case codes.PermissionDenied, codes.Unauthenticated:
			unreadable = append(unreadable, scope)
			return nil
		case codes.OK:
		default:
			return fmt.Errorf("read %s access policy: %w", scope, err)
		}
		for _, binding := range policy.GetBindings() {
			if binding.GetRole() != "owner" {
				continue
			}
			for _, member := range binding.GetMembers() {
				ref, ok := strings.CutPrefix(member, "user:system:serviceaccount:")
				if !ok {
					continue
				}
				namespace, name, found := strings.Cut(ref, ":")
				if !found || namespace == "" || name == "" || strings.ContainsAny(ref, "/ ") || strings.Contains(name, ":") {
					return fmt.Errorf("invalid service account in %s policy: %q", scope, member)
				}
				accounts = append(accounts, namespace+"/"+name)
			}
		}
		return nil
	}
	global, err := c.control.GetGlobalAccessPolicy(ctx, &ateapipb.GetGlobalAccessPolicyRequest{Name: "default"})
	if err := add("global", global, err); err != nil {
		return nil, nil, err
	}
	local, err := c.control.GetAtespaceAccessPolicy(ctx, &ateapipb.GetAtespaceAccessPolicyRequest{
		Atespace: &ateapipb.ObjectRef{Name: c.options.Atespace}, Name: "default",
	})
	if err := add("atespace "+c.options.Atespace, local, err); err != nil {
		return nil, nil, err
	}
	slices.Sort(accounts)
	return slices.Compact(accounts), unreadable, nil
}

// Grant makes member a role of the client's atespace, keeping every other binding of its access
// policy, and reports whether the policy changed. A policy changed by someone else between the
// read and the write is refused by Substrate rather than overwritten.
func (c *Client) Grant(ctx context.Context, role, member string) (bool, error) {
	atespace := &ateapipb.ObjectRef{Name: c.options.Atespace}
	policy, err := c.control.GetAtespaceAccessPolicy(ctx, &ateapipb.GetAtespaceAccessPolicyRequest{Atespace: atespace, Name: "default"})
	if status.Code(err) == codes.NotFound {
		if err := c.checkAtespace(ctx, atespace); err != nil {
			return false, err
		}
		_, err = c.control.CreateAtespaceAccessPolicy(ctx, &ateapipb.CreateAtespaceAccessPolicyRequest{
			Atespace: atespace,
			AccessPolicy: &ateapipb.AccessPolicy{
				Metadata: &ateapipb.ResourceMetadata{Name: "default"},
				Bindings: []*ateapipb.Binding{{Role: role, Members: []string{member}}},
			},
		})
		if err != nil {
			return false, fmt.Errorf("create the access policy of atespace %s: %w", c.options.Atespace, err)
		}
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the access policy of atespace %s: %w", c.options.Atespace, err)
	}
	if !bind(policy, role, member) {
		return false, nil
	}
	if _, err := c.control.UpdateAtespaceAccessPolicy(ctx, &ateapipb.UpdateAtespaceAccessPolicyRequest{Atespace: atespace, AccessPolicy: policy}); err != nil {
		return false, fmt.Errorf("update the access policy of atespace %s: %w", c.options.Atespace, err)
	}
	return true, nil
}

// bind adds member to policy's binding of role, adding the binding if it has none, and reports
// whether it had to.
func bind(policy *ateapipb.AccessPolicy, role, member string) bool {
	for _, binding := range policy.GetBindings() {
		if binding.GetRole() != role {
			continue
		}
		if slices.Contains(binding.GetMembers(), member) {
			return false
		}
		binding.Members = append(binding.Members, member)
		return true
	}
	policy.Bindings = append(policy.Bindings, &ateapipb.Binding{Role: role, Members: []string{member}})
	return true
}
