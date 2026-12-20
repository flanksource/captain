package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/captain/pkg/substrate/enroll"
	"github.com/flanksource/clicky"
	"github.com/flanksource/clicky/prompt"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"k8s.io/client-go/kubernetes"
)

type substrateGrant struct {
	role  string
	as    *enroll.ServiceAccountRef
	token substrateGrantToken
}

func (w substrateWizard) promptGrant(ctx context.Context, target substrate.Options, kube kubernetes.Interface, account string) (substrateGrant, error) {
	_, checkErr := listTemplates(ctx, target)
	if status.Code(checkErr) != codes.PermissionDenied {
		return substrateGrant{}, checkErr
	}
	answer, err := w.ask(ctx, clicky.PromptFormOptions{
		Title:  fmt.Sprintf("%s cannot list templates in %s", account, target.Atespace),
		Schema: prompt.ConfirmSchema("Grant access?"), Default: map[string]any{"value": false},
	})
	if err != nil {
		return substrateGrant{}, err
	}
	if answer["value"] != true {
		return substrateGrant{}, fmt.Errorf("access not granted to %s: %w", account, checkErr)
	}
	if w.grantAs != "" {
		return w.selectGrant(ctx, nil, "")
	}
	owners, warning, err := substrateOwners(ctx, target, kube)
	if err != nil {
		return substrateGrant{}, fmt.Errorf("discover substrate owners (or specify --grant-as namespace/name): %w", err)
	}
	if len(owners) > 0 {
		return w.selectGrant(ctx, owners, warning)
	}
	reader, err := w.policyReader(ctx, kube, target.Control)
	if err != nil {
		return substrateGrant{}, err
	}
	var token substrateGrantToken
	if err := token.authorize(ctx, kube, &target, *reader); err != nil {
		return substrateGrant{}, err
	}
	owners, warning, err = substrateOwners(ctx, target, kube)
	if err != nil {
		return substrateGrant{}, err
	}
	if len(owners) == 0 {
		return substrateGrant{}, fmt.Errorf("%s/%s: %s Specify --grant-as namespace/name", reader.Namespace, reader.Name, warning)
	}
	grant, err := w.selectGrant(ctx, owners, warning)
	grant.token = token
	return grant, err
}

func (w substrateWizard) selectGrant(ctx context.Context, owners []string, warning string) (substrateGrant, error) {
	title := "Substrate access"
	if warning != "" {
		title += " — " + warning
	}
	field := map[string]any{"type": "string", "title": "Grant access as"}
	if len(owners) > 0 {
		field["enum"] = owners
		field["description"] = "Choose an owner service account."
	} else {
		field["description"] = "Enter an owner as namespace/name or use --grant-as."
		field["pattern"] = `^[^/\s]+/[^/\s]+$`
	}
	schema, err := json.Marshal(map[string]any{
		"type": "object", "required": []string{"role", "grant-as"}, "x-order": []string{"role", "grant-as"},
		"properties": map[string]any{
			"role":     map[string]any{"type": "string", "title": "Atespace role", "enum": substrateRoles},
			"grant-as": field,
		},
	})
	if err != nil {
		return substrateGrant{}, err
	}
	answer, err := w.ask(ctx, clicky.PromptFormOptions{Title: title, Schema: schema,
		Default: map[string]any{"role": w.role, "grant-as": w.grantAs}})
	if err != nil {
		return substrateGrant{}, err
	}
	role, _ := answer["role"].(string)
	if err := validateSubstrateRole(role); err != nil {
		return substrateGrant{}, err
	}
	owner, _ := answer["grant-as"].(string)
	as, err := parseServiceAccountRef(owner)
	if err != nil {
		return substrateGrant{}, fmt.Errorf("--grant-as: %w", err)
	}
	if len(owners) > 0 && !slices.Contains(owners, owner) {
		return substrateGrant{}, fmt.Errorf("%q is not an eligible substrate owner", owner)
	}
	return substrateGrant{role: role, as: as}, nil
}

func substrateOwners(ctx context.Context, options substrate.Options, kube kubernetes.Interface) ([]string, string, error) {
	client, err := substrate.Dial(options)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	owners, unreadable, err := client.OwnerServiceAccounts(ctx)
	if err != nil {
		return nil, "", err
	}
	var warning string
	if len(unreadable) > 0 {
		warning = "Cannot read access policies for " + strings.Join(unreadable, ", ") + "."
		if len(owners) == 0 {
			return nil, warning, nil
		}
	}
	if len(owners) == 0 {
		return nil, "", fmt.Errorf("no service account owners for atespace %s", options.Atespace)
	}
	eligible, err := eligibleSubstrateOwners(ctx, kube, owners)
	return eligible, warning, err
}

func eligibleSubstrateOwners(ctx context.Context, client kubernetes.Interface, owners []string) ([]string, error) {
	var eligible []string
	for _, owner := range owners {
		account, err := parseServiceAccountRef(owner)
		if err != nil {
			return nil, err
		}
		allowed, err := account.CanMintToken(ctx, client)
		if err != nil {
			return nil, fmt.Errorf("check token permission for %s: %w", owner, err)
		}
		if allowed {
			eligible = append(eligible, owner)
		}
	}
	if len(eligible) == 0 {
		return nil, fmt.Errorf("your Kubernetes context cannot mint tokens for any discovered owner")
	}
	return eligible, nil
}
