package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"slices"
	"strings"

	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/clicky"
	"github.com/spf13/cobra"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientapi "k8s.io/client-go/tools/clientcmd/api"
)

func AddSubstrateConfigure(parent *cobra.Command) *cobra.Command {
	cmd := clicky.AddNamedCommandWithContext("configure", parent, SubstrateConfigureOptions{}, RunSubstrateConfigure)
	cmd.Short = "Enroll or renew a substrate backend. Run without options or with -i for the wizard."
	// Own -i so Clicky doesn't also open the generic single-step form before context selection.
	cmd.Flags().BoolP("interactive", "i", false, "Select a Kubernetes context and substrate endpoints interactively")
	cmd.PreRunE = substrateConfigurePreRun(clicky.PromptForm)
	return cmd
}

type substrateForm func(context.Context, clicky.PromptFormOptions) (map[string]any, error)

type substratePromptKey struct{}

type substrateWizard struct {
	ask           substrateForm
	role, grantAs string
}

func substrateConfigurePreRun(ask substrateForm) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		interactive, err := cmd.Flags().GetBool("interactive")
		if err != nil || (!interactive && cmd.Flags().NFlag() > 0) {
			return err
		}
		modelOnly, err := cmd.Flags().GetBool("model-only")
		if err != nil {
			return err
		}
		if modelOnly {
			return promptSubstrateModels(cmd, ask, true)
		}
		rules := clientcmd.NewDefaultClientConfigLoadingRules()
		rules.ExplicitPath = cmd.Flag("kubeconfig").Value.String()
		cfg, err := rules.Load()
		if err != nil {
			return fmt.Errorf("load kubeconfig: %w", err)
		}
		if len(cfg.Contexts) == 0 {
			return fmt.Errorf("no Kubernetes contexts found in %v", rules.GetLoadingPrecedence())
		}
		form, err := substrateContextForm(cmd, cfg)
		if err != nil {
			return err
		}
		values, err := ask(cmd.Context(), form)
		if err != nil {
			return err
		}
		if name, _ := values["backend-name"].(string); name == "" {
			cluster, _ := values["kube-context"].(string)
			values["backend-name"] = substrateContextName(cluster)
		}
		form, err = substrateEnrollmentForm(cmd, values, cfg)
		if err != nil {
			return err
		}
		settings, err := ask(cmd.Context(), form)
		if err != nil {
			return err
		}
		for key := range form.Default {
			value := cmd.Flag(key).DefValue
			if answer, ok := settings[key]; ok {
				value = fmt.Sprint(answer)
			}
			if err := cmd.Flags().Set(key, value); err != nil {
				return err
			}
		}
		if err := cmd.Flags().Set("backend-name", fmt.Sprint(values["backend-name"])); err != nil {
			return err
		}
		if err := cmd.Flags().Set("kube-context", fmt.Sprint(values["kube-context"])); err != nil {
			return err
		}
		if err := promptSubstrateModels(cmd, ask, false); err != nil {
			return err
		}
		wizard := substrateWizard{ask: ask, grantAs: cmd.Flag("grant-as").Value.String()}
		if role := cmd.Flag("role"); role.Changed {
			wizard.role = role.Value.String()
		}
		cmd.SetContext(context.WithValue(cmd.Context(), substratePromptKey{}, wizard))
		return nil
	}
}

func substrateContextForm(cmd *cobra.Command, cfg *clientapi.Config) (clicky.PromptFormOptions, error) {
	selected := cmp.Or(cmd.Flag("kube-context").Value.String(), cfg.CurrentContext)
	if selected != "" && cfg.Contexts[selected] == nil {
		return clicky.PromptFormOptions{}, fmt.Errorf("unknown kube-context %q", selected)
	}
	contexts := slices.Sorted(maps.Keys(cfg.Contexts))
	picker := map[string]any{"type": "string", "title": "Kubernetes context", "x-clicky-component": "k8s-context-selector", "enum": contexts}
	name := cmd.Flag("backend-name").Value.String()
	if !cmd.Flag("backend-name").Changed {
		name = substrateContextName(selected)
		var changes []map[string]any
		for _, key := range contexts {
			changes = append(changes, map[string]any{
				"when": map[string]string{"const": key}, "set": map[string]string{"backend-name": substrateContextName(key)},
			})
		}
		picker["x-on-change"] = changes
	}
	schema, err := json.Marshal(map[string]any{
		"type": "object", "required": []string{"kube-context"},
		"x-order": []string{"kube-context", "backend-name", "discover"},
		"properties": map[string]any{
			"backend-name": map[string]any{"type": "string", "title": "Backend name", "description": "Defaults to the selected Kubernetes context."},
			"kube-context": picker,
			"discover":     map[string]any{"type": "boolean", "title": "Discover Kubernetes gateways, ingresses and issuer", "description": "Disable to enter addresses and namespace manually."},
		},
	})
	return clicky.PromptFormOptions{Title: "Substrate backend", Schema: schema, Default: map[string]any{
		"backend-name": name, "kube-context": selected,
		"discover": !cmd.Flag("env-api").Changed || !cmd.Flag("control").Changed,
	}}, err
}

func substrateContextName(name string) string {
	return strings.ReplaceAll(strings.TrimSpace(name), "/", "-")
}

func substrateEnrollmentForm(cmd *cobra.Command, values map[string]any, cfg *clientapi.Config) (clicky.PromptFormOptions, error) {
	name, _ := values["backend-name"].(string)
	cluster, _ := values["kube-context"].(string)
	if name == "" || cluster == "" || cfg.Contexts[cluster] == nil {
		return clicky.PromptFormOptions{}, fmt.Errorf("backend name and Kubernetes context are required")
	}
	config, _, err := captainconfig.Load()
	if err != nil {
		return clicky.PromptFormOptions{}, err
	}
	backend, exists := config.Sandbox.Backends[name]
	if exists && backend.Kind != "substrate" {
		return clicky.PromptFormOptions{}, fmt.Errorf("sandbox backend %q is a %s backend", name, backend.Kind)
	}
	var discovery substrateDiscovery
	if values["discover"] == true {
		issuer := cmd.Flag("issuer").Value.String()
		if cmd.Flag("namespace").Changed {
			issuer = ""
		}
		discovery, err = substrateEndpoints(cmd.Context(), kubeClientOptions{Context: cluster, Kubeconfig: cmd.Flag("kubeconfig").Value.String()}, issuer)
		if err != nil {
			return clicky.PromptFormOptions{}, err
		}
	}
	var order []string
	required := []string{"env-api", "control", "template", "namespace", "issuer", "lifetime", "atespace"}
	fields := map[string]any{}
	defaults := map[string]any{}
	for _, item := range []struct{ key, title string }{
		{"env-api", "Environment API endpoint"}, {"control", "Control plane endpoint"},
		{"template", "Actor template"}, {"atespace", "Atespace"},
		{"namespace", "Namespace"}, {"issuer", "Certificate issuer"},
		{"service-account", "Service account"}, {"create-service-account", "Create service account"},
		{"lifetime", "Credential lifetime"},
	} {
		order = append(order, item.key)
		field, value := substrateEnrollmentField(cmd, item.key, backend, discovery.endpoints[item.key])
		if item.key == "atespace" {
			value, err = substrateAtespaceField(cmd.Context(), backend, field, defaults["control"], value)
			if err != nil {
				return clicky.PromptFormOptions{}, err
			}
		}
		field["title"] = item.title
		fields[item.key], defaults[item.key] = field, value
	}
	if !cmd.Flag("namespace").Changed {
		defaults["namespace"] = cmp.Or(discovery.clientNamespace, cfg.Contexts[cluster].Namespace, cmd.Flag("namespace").DefValue)
	}
	if defaults["template"] == "" && defaults["namespace"] == "gavel" && defaults["issuer"] == "substrate-clients" &&
		len(discovery.endpoints["env-api"]) > 0 && len(discovery.endpoints["control"]) > 0 {
		defaults["template"] = "gavel-runner"
	}
	schema, err := json.Marshal(map[string]any{
		"type": "object", "properties": fields, "x-order": order,
		"required": required,
	})
	return clicky.PromptFormOptions{Title: fmt.Sprintf("Enroll %s on %s", name, cluster), Schema: schema, Default: defaults}, err
}

func substrateEnrollmentField(cmd *cobra.Command, key string, backend captainconfig.SandboxBackend, choices []string) (map[string]any, any) {
	flag := cmd.Flag(key)
	field := map[string]any{"description": flag.Usage, "type": "string"}
	value := flag.Value.String()
	if key == "create-service-account" {
		field["type"] = "boolean"
		return field, value == "true"
	}
	if !flag.Changed {
		option := key
		if key == "env-api" {
			option = "envAPI"
		}
		if saved, ok := backend.Options[option].(string); ok {
			value = saved
		} else if len(choices) == 1 {
			value = choices[0]
		}
	}
	if key == "env-api" || key == "control" {
		field["x-clicky-component"] = "k8s-url-selector"
		if len(choices) > 0 {
			if value != "" && !slices.Contains(choices, value) {
				choices = append(choices, value)
			}
			field["enum"] = choices
		}
	}
	return field, value
}

type substrateDiscovery struct {
	endpoints       map[string][]string
	clientNamespace string
}

func substrateEndpoints(ctx context.Context, kube kubeClientOptions, issuer string) (substrateDiscovery, error) {
	client, _, err := kubernetesClient(kube)
	if err != nil {
		return substrateDiscovery{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, preflightTimeout)
	defer cancel()
	list, err := client.NetworkingV1().Ingresses(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return substrateDiscovery{}, fmt.Errorf("list ingresses in %s (disable discovery for manual entry): %w", kube.Context, err)
	}
	result, err := substrateGateways(ctx, kube, issuer)
	if err != nil {
		return substrateDiscovery{}, err
	}
	endpoints := result.endpoints
	namespaces := map[string]bool{}
	for _, ingress := range list.Items {
		for _, rule := range ingress.Spec.Rules {
			if rule.Host == "" || strings.Contains(rule.Host, "*") {
				continue
			}
			for service, key := range substrateAPIFields {
				matches := ingress.Name == service
				if rule.HTTP != nil {
					for _, path := range rule.HTTP.Paths {
						matches = matches || (path.Backend.Service != nil && path.Backend.Service.Name == service)
					}
				}
				if matches {
					endpoints[key] = append(endpoints[key], net.JoinHostPort(rule.Host, "443"))
					secret := ingress.Annotations["nginx.ingress.kubernetes.io/auth-tls-secret"]
					if ns, name, ok := strings.Cut(secret, "/"); ok && ns != "" && name != "" {
						namespaces[ns] = true
					}
				}
			}
		}
	}
	for key, addresses := range endpoints {
		slices.Sort(addresses)
		endpoints[key] = slices.Compact(addresses)
	}
	if result.clientNamespace == "" && len(namespaces) == 1 {
		result.clientNamespace = slices.Collect(maps.Keys(namespaces))[0]
	}
	return result, nil
}
