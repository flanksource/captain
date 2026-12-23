package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/sandbox/substraterun"
	"github.com/flanksource/captain/pkg/substrate"
	"github.com/flanksource/clicky"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func substrateAtespaceField(ctx context.Context, backend captainconfig.SandboxBackend, field map[string]any, control, value any) (string, error) {
	name, _ := value.(string)
	if name == "" {
		name = "ate-env"
	}
	if backend.Kind == "" || backend.Options["control"] != control {
		return name, nil
	}
	// Renewal exists to replace unusable credentials, so failing to use them only costs the atespace list.
	options, err := substraterun.ClientOptions(api.SandboxConfig{Kind: api.SandboxSubstrate, Options: backend.Options})
	if err != nil {
		return "", err
	}
	client, err := substrate.Dial(options)
	if err != nil {
		field["description"] = fmt.Sprintf("Cannot list atespaces with saved credentials (%v). Enter an existing atespace.", err)
		return name, nil
	}
	defer func() { _ = client.Close() }()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	names, err := client.ListAtespaces(ctx)
	if status.Code(err) == codes.PermissionDenied || status.Code(err) == codes.Unauthenticated {
		field["description"] = "Cannot list atespaces with saved credentials. Enter an existing atespace."
		return name, nil
	}
	if err != nil {
		return "", err
	}
	if len(names) == 0 {
		field["description"] = "No atespaces visible. Enter an existing atespace."
		return name, nil
	}
	field["enum"] = names
	if !slices.Contains(names, name) {
		field["description"] = fmt.Sprintf("%q is not listed. Select an existing atespace.", name)
		return "", nil
	}
	return name, nil
}

func grantSubstrateRole(ctx context.Context, options *substrate.Options, role, member string) (bool, error) {
	grant := func() (bool, error) {
		client, err := substrate.Dial(*options)
		if err != nil {
			return false, err
		}
		defer func() { _ = client.Close() }()
		return client.Grant(ctx, role, member)
	}
	granted, err := grant()
	wizard, _ := ctx.Value(substratePromptKey{}).(substrateWizard)
	var missing *substrate.MissingAtespaceError
	if wizard.ask == nil || !errors.As(err, &missing) || len(missing.Available) == 0 {
		return granted, err
	}
	schema, err := json.Marshal(map[string]any{
		"type": "object", "required": []string{"atespace"},
		"properties": map[string]any{"atespace": map[string]any{
			"type": "string", "title": "Atespace", "enum": missing.Available, "description": "Grant to " + member,
		}},
	})
	if err != nil {
		return false, err
	}
	answer, err := wizard.ask(ctx, clicky.PromptFormOptions{
		Title: fmt.Sprintf("Atespace %q does not exist. Where should Captain grant %s?", missing.Name, role), Schema: schema,
	})
	if err != nil {
		return false, err
	}
	name, _ := answer["atespace"].(string)
	if !slices.Contains(missing.Available, name) {
		return false, fmt.Errorf("select an existing atespace from %v", missing.Available)
	}
	options.Atespace = name
	return grant()
}
