// Package tools is captain's chat tool registry runtime: the approval gate, the
// per-request preference resolution, and the definition resolver every provider
// runs so the API and agent runtimes cannot disagree about the visible tool set.
//
// The data model it operates on — ToolPolicy, ToolInfo, ToolDefinition and the
// catalog DTOs — is owned by pkg/api and aliased here. There is one permission
// vocabulary and one set of rules for it; this package holds none of them.
//
// It is genkit-free: the genkit binding (registering these as model tools) and
// the clicky-RPC→tool mapping live in the consumer (clicky/aichat), which imports
// this package. A tool that projects a clicky operation carries that operation
// itself (api.ToolInfo.Operation), so a rule can select on its entity, verb,
// scope or method without either side keeping a string copy of them in step.
package tools

import (
	"context"
	"fmt"

	"github.com/flanksource/captain/pkg/api"
)

// The tool permission vocabulary is owned by pkg/api. These are aliases so a
// consumer already importing this package does not need both imports; there is
// exactly one vocabulary and one set of rules behind them.
type (
	ToolPolicy         = api.ToolPolicy
	ToolPreferences    = api.ToolPreferences
	ToolInfo           = api.ToolInfo
	ToolDefinition     = api.ToolDefinition
	ToolCatalog        = api.ToolCatalog
	ToolCatalogEntry   = api.ToolCatalogEntry
	ToolMatch          = api.ToolMatch
	PermissionRule     = api.PermissionRule
	PermissionPolicy   = api.PermissionPolicy
	PermissionStrategy = api.PermissionStrategy
	HTTPVerbStrategy   = api.HTTPVerbStrategy
	MCPHintStrategy    = api.MCPHintStrategy
)

const (
	ToolPolicyAuto  = api.ToolPolicyAuto
	ToolPolicyAsk   = api.ToolPolicyAsk
	ToolPolicyAllow = api.ToolPolicyAllow
	ToolPolicyDeny  = api.ToolPolicyDeny
)

// Re-exported so catalog builders can stay on this package's import.
var (
	CustomCatalogEntry  = api.CustomCatalogEntry
	ApplyToolMetadata   = api.ApplyToolMetadata
	PreferenceKey       = api.PreferenceKey
	ObjectSchema        = api.ObjectSchema
	StringMetadata      = api.StringMetadata
	BoolMetadata        = api.BoolMetadata
	DefaultToolPolicy   = api.DefaultToolPolicy
	NormalizeToolPolicy = api.NormalizeToolPolicy
	ParseToolPolicy     = api.ParseToolPolicy
	DefaultStrategies   = api.DefaultStrategies
	ResolveStrategies   = api.ResolveStrategies
)

// ApprovalPolicy reports whether a tool call must be approved before it runs.
type ApprovalPolicy func(toolName string, input any) bool

// ToolApprovalPolicy is the metadata-aware approval hook; it takes precedence
// over ApprovalPolicy when both are configured.
type ToolApprovalPolicy func(tool ToolInfo, input any) bool

// ApprovalPredicate is the internal gate type shared by the resolvers.
type ApprovalPredicate func(tool ToolInfo, input any) bool

// ResolveApprovalPolicy picks the effective gate: an explicit tool policy wins,
// then a name-based policy, then an exact-name list, else nil (auto-approve).
func ResolveApprovalPolicy(toolPolicy ToolApprovalPolicy, policy ApprovalPolicy, names []string) ApprovalPredicate {
	if toolPolicy != nil {
		return ApprovalPredicate(toolPolicy)
	}
	if policy != nil {
		return func(tool ToolInfo, input any) bool {
			return policy(tool.Name, input)
		}
	}
	return RequireApprovalFor(names)
}

// RequireApprovalFor builds a predicate requiring approval for exactly the named
// tools. An empty list yields nil (auto-approve everything).
func RequireApprovalFor(names []string) ApprovalPredicate {
	if len(names) == 0 {
		return nil
	}
	set := make(map[string]bool, len(names))
	for _, n := range names {
		set[n] = true
	}
	return func(tool ToolInfo, _ any) bool {
		return set[tool.Name]
	}
}

type toolRuntimeConfig struct {
	preferences     ToolPreferences
	defaultApproval ApprovalPredicate
}

type toolRuntimeContextKey struct{}

// WithRuntime stores the per-request tool preferences + default approval gate on
// the context so a tool handler can resolve its approval decision.
func WithRuntime(ctx context.Context, prefs ToolPreferences, defaultApproval ApprovalPredicate) context.Context {
	return context.WithValue(ctx, toolRuntimeContextKey{}, toolRuntimeConfig{preferences: prefs, defaultApproval: defaultApproval})
}

func runtimeConfig(ctx context.Context) (toolRuntimeConfig, bool) {
	cfg, ok := ctx.Value(toolRuntimeContextKey{}).(toolRuntimeConfig)
	return cfg, ok
}

// ShouldRequireApproval resolves whether a tool call must be approved, honoring
// (in order) the per-request preference, the tool's default permission, the
// runtime's default approval gate, and finally the supplied fallback.
func ShouldRequireApproval(ctx context.Context, fallback ApprovalPredicate, tool ToolInfo, input any) bool {
	if ctx != nil {
		if cfg, ok := runtimeConfig(ctx); ok {
			if preferred, ok := EffectivePreference(cfg.preferences, tool); ok {
				if decision, handled := preferred.ApprovalDecision(); handled {
					return decision
				}
			}
			if decision, handled := tool.DefaultPermission.ApprovalDecision(); handled {
				return decision
			}
			if cfg.defaultApproval != nil {
				return cfg.defaultApproval(tool, input)
			}
		}
	}
	if decision, handled := tool.DefaultPermission.ApprovalDecision(); handled {
		return decision
	}
	if fallback == nil {
		return false
	}
	return fallback(tool, input)
}

// EffectivePreference resolves the policy for a tool: an exact tool-name
// preference wins, else the tool's group preference; ungrouped tools resolve by
// their own name.
func EffectivePreference(prefs ToolPreferences, info ToolInfo) (ToolPolicy, bool) {
	if policy, ok := NormalizedPreference(prefs, info.Name); ok {
		return policy, true
	}
	if info.Group != "" {
		return NormalizedPreference(prefs, info.Group)
	}
	return "", false
}

// NormalizedPreference looks up and normalizes a preference by key.
func NormalizedPreference(prefs ToolPreferences, name string) (ToolPolicy, bool) {
	if len(prefs) == 0 {
		return "", false
	}
	policy, ok := prefs[name]
	if !ok {
		return "", false
	}
	return NormalizeToolPolicy(string(policy))
}

// ResolveOptions carries the shapes a caller may express tool authority in.
//
// All are evaluated through ONE ordered chain, so a spec that sets several
// cannot get different answers for the same tool. Base is lowest, Preferences
// are lowered next and Policy is appended last, which makes a per-turn rule beat
// an inherited preference and both beat the deployment's own baseline — the
// layering the whole design turns on.
type ResolveOptions struct {
	// Base is the rule list the deployment itself installs — group baselines and
	// app-wide overrides that hold for every turn. It is the weakest rule layer
	// so a per-turn preference or rule still wins: an application stating that
	// live provider tools are off by default must not thereby outrank the user
	// switching one back on.
	Base PermissionPolicy
	// Preferences is the legacy flat tool→policy map, keyed by tool name or
	// group. Lowered through api.FromPreferences rather than matched separately.
	Preferences ToolPreferences
	// Policy is the ordered, last-match-wins rule list.
	Policy PermissionPolicy
	// Strategies derive an answer for the tools no rule mentions, weakest first.
	// Nil takes DefaultStrategies: the HTTP method, then the safety hints. A
	// caller states its own ordering here at the point it hands its tools over,
	// rather than each producer resolving an answer before captain sees it.
	Strategies []PermissionStrategy
}

// EffectiveStrategies is the derivation chain these options resolve through.
func (o ResolveOptions) EffectiveStrategies() []PermissionStrategy {
	if o.Strategies == nil {
		return DefaultStrategies()
	}
	return o.Strategies
}

// EffectivePolicy is the single ordered list these options resolve through.
func (o ResolveOptions) EffectivePolicy() PermissionPolicy {
	return o.Base.Append(api.FromPreferences(o.Preferences)).Append(o.Policy)
}

// Resolver validates these options and combines their layers into the single
// chain every tool is answered through. Building it once per batch keeps the
// combined rule list off the per-tool path, and validating here means an
// authoring mistake surfaces once rather than as a per-tool answer nobody chose.
func (o ResolveOptions) Resolver() (ToolResolver, error) {
	if err := o.Base.Validate(); err != nil {
		return ToolResolver{}, err
	}
	if err := o.Preferences.Validate(); err != nil {
		return ToolResolver{}, err
	}
	if err := o.Policy.Validate(); err != nil {
		return ToolResolver{}, err
	}
	return ToolResolver{policy: o.EffectivePolicy(), strategies: o.EffectiveStrategies()}, nil
}

// ToolResolver answers what authority a tool ends up with. It is exported
// because a served catalog has to answer that question about tools it holds no
// handler for: sharing one resolver rather than restating the layer order is
// what keeps a catalog's advertised permission and the executor's enforced one
// from drifting apart.
type ToolResolver struct {
	policy     PermissionPolicy
	strategies []PermissionStrategy
}

// Resolve reads the layers weakest to strongest: what the tool's own facts
// imply, then what its author registered explicitly, then what an operator's
// rules say.
//
// The result is never `auto`. At the registration and rule layers `auto` is not
// an answer but a refusal to give one, handing the tool back to what its facts
// imply; a tool no layer speaks for is asked about.
func (r ToolResolver) Resolve(info ToolInfo) (ToolPolicy, error) {
	policy, _ := ResolveStrategies(r.strategies, info)
	// A registration is validated even when it defers, so a typo is caught
	// rather than silently deferring.
	if info.DefaultPermission != "" {
		registered, ok := NormalizeToolPolicy(string(info.DefaultPermission))
		if !ok {
			return "", fmt.Errorf("tool %q has invalid default permission %q", info.Name, info.DefaultPermission)
		}
		if registered != ToolPolicyAuto {
			policy = registered
		}
	}
	if resolved, matched := r.policy.Resolve(info); matched && resolved != ToolPolicyAuto {
		policy = resolved
	}
	if policy == ToolPolicyAuto {
		policy = ToolPolicyAsk
	}
	return policy, nil
}

// toolInfo projects a definition onto the subject a rule matches against. It
// carries the full identity — parent, hints and the originating operation —
// because a rule may select on any of them; passing only name and group is what
// limited matching to exact strings before.
func toolInfo(definition api.ToolDefinition) ToolInfo {
	return ToolInfo{
		Name:              definition.Name,
		Group:             definition.Group,
		Parent:            definition.Parent,
		Icon:              definition.Icon,
		DefaultPermission: definition.DefaultPermission,
		Strict:            definition.Strict,
		ReadOnlyHint:      definition.ReadOnlyHint,
		DestructiveHint:   definition.DestructiveHint,
		IdempotentHint:    definition.IdempotentHint,
		Operation:         definition.Operation,
		Annotations:       definition.Annotations,
	}
}

// ResolveDefinitions validates caller tools, resolves each against the ordered
// permission policy, omits denied tools, and writes the effective permission onto
// a copy of each selected definition. Every provider uses this function so the
// API and agent runtimes cannot disagree about the visible tool set.
//
// A denied tool is dropped rather than marked: for a caller tool captain owns the
// MCP server, so omission IS the enforcement — which is why a deny is honoured
// even on backends whose own CLI has no tool filter.
func ResolveDefinitions(definitions []api.ToolDefinition, opts ResolveOptions) ([]api.ToolDefinition, error) {
	policies, err := resolveDefinitionPolicies(definitions, opts)
	if err != nil {
		return nil, err
	}
	selected := make([]api.ToolDefinition, 0, len(definitions))
	for _, definition := range definitions {
		policy := policies[definition.Name]
		if policy == ToolPolicyDeny {
			continue
		}
		if definition.InputSchema, err = inputSchema(definition.Name, definition.InputSchema); err != nil {
			return nil, err
		}
		definition.DefaultPermission = policy
		selected = append(selected, definition)
	}
	return selected, nil
}

// ResolveToolPermissions returns the final authority for every caller tool,
// including denied tools that execution omits from the served MCP catalog.
func ResolveToolPermissions(definitions []api.ToolDefinition, opts ResolveOptions) (map[string]ToolPolicy, error) {
	return resolveDefinitionPolicies(definitions, opts)
}

func resolveDefinitionPolicies(definitions []api.ToolDefinition, opts ResolveOptions) (map[string]ToolPolicy, error) {
	resolver, err := opts.Resolver()
	if err != nil {
		return nil, err
	}
	policies := make(map[string]ToolPolicy, len(definitions))
	for _, definition := range definitions {
		if definition.Name == "" {
			return nil, fmt.Errorf("caller tool name cannot be empty")
		}
		if !api.ValidToolName(definition.Name) {
			return nil, fmt.Errorf("caller tool name %q contains unsupported characters", definition.Name)
		}
		if _, exists := policies[definition.Name]; exists {
			return nil, fmt.Errorf("duplicate caller tool %q", definition.Name)
		}
		if definition.Handler == nil {
			return nil, fmt.Errorf("caller tool %q has no handler", definition.Name)
		}
		policy, err := resolver.Resolve(toolInfo(definition))
		if err != nil {
			return nil, err
		}
		// Asking is how this tool gets its answers, so a rule that allows it, as
		// one for read-only tools does, cannot skip the question. A deny still does.
		if definition.AsksUser && definition.DefaultPermission == ToolPolicyAsk && policy == ToolPolicyAllow {
			policy = ToolPolicyAsk
		}
		// One whose handler asks the person itself needs no approval to ask.
		if definition.AsksUser && definition.DefaultPermission == ToolPolicyAllow && policy == ToolPolicyAsk {
			policy = ToolPolicyAllow
		}
		policies[definition.Name] = policy
	}
	return policies, nil
}
