package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"

	"github.com/invopop/jsonschema"
	orderedmap "github.com/pb33f/ordered-map/v2"
)

type SandboxFilesystemAccess string

const (
	SandboxFilesystemReadOnly       SandboxFilesystemAccess = "read-only"
	SandboxFilesystemWorkspaceWrite SandboxFilesystemAccess = "workspace-write"
)

func (a SandboxFilesystemAccess) Valid() bool {
	return a == "" || a == SandboxFilesystemReadOnly || a == SandboxFilesystemWorkspaceWrite
}

type SandboxNetworkAccess string

const (
	SandboxNetworkDisabled     SandboxNetworkAccess = "disabled"
	SandboxNetworkRestricted   SandboxNetworkAccess = "restricted"
	SandboxNetworkUnrestricted SandboxNetworkAccess = "unrestricted"
)

func (a SandboxNetworkAccess) Valid() bool {
	return a == "" || a == SandboxNetworkDisabled || a == SandboxNetworkRestricted || a == SandboxNetworkUnrestricted
}

// NativeSandboxPolicy is Captain's provider-neutral filesystem/network policy.
// Translators publish which fields they can honour and reject every configured
// field they cannot express; native provider settings never enter a Spec.
type NativeSandboxPolicy struct {
	Required    *bool                     `json:"required,omitempty" yaml:"required,omitempty"`
	Filesystem  *SandboxFilesystemPolicy  `json:"filesystem,omitempty" yaml:"filesystem,omitempty"`
	Network     *SandboxNetworkPolicy     `json:"network,omitempty" yaml:"network,omitempty"`
	Commands    *SandboxCommandPolicy     `json:"commands,omitempty" yaml:"commands,omitempty"`
	Credentials *SandboxCredentialsPolicy `json:"credentials,omitempty" yaml:"credentials,omitempty"`
	Platform    *SandboxPlatformPolicy    `json:"platform,omitempty" yaml:"platform,omitempty"`
}

type SandboxFilesystemPolicy struct {
	SandboxListMarkers `yaml:",inline"`
	Access             SandboxFilesystemAccess `json:"access,omitempty" yaml:"access,omitempty"`
	WritableRoots      []string                `json:"writableRoots,omitempty" yaml:"writableRoots,omitempty"`
	ReadableRoots      []string                `json:"readableRoots,omitempty" yaml:"readableRoots,omitempty"`
	DeniedReadRoots    []string                `json:"deniedReadRoots,omitempty" yaml:"deniedReadRoots,omitempty"`
	DeniedWriteRoots   []string                `json:"deniedWriteRoots,omitempty" yaml:"deniedWriteRoots,omitempty"`
	IncludeSystemTemp  *bool                   `json:"includeSystemTemp,omitempty" yaml:"includeSystemTemp,omitempty"`
}

type SandboxNetworkPolicy struct {
	SandboxListMarkers  `yaml:",inline"`
	Access              SandboxNetworkAccess `json:"access,omitempty" yaml:"access,omitempty"`
	AllowedDomains      []string             `json:"allowedDomains,omitempty" yaml:"allowedDomains,omitempty"`
	DeniedDomains       []string             `json:"deniedDomains,omitempty" yaml:"deniedDomains,omitempty"`
	AllowedUnixSockets  []string             `json:"allowedUnixSockets,omitempty" yaml:"allowedUnixSockets,omitempty"`
	AllowAllUnixSockets *bool                `json:"allowAllUnixSockets,omitempty" yaml:"allowAllUnixSockets,omitempty"`
	AllowLocalBinding   *bool                `json:"allowLocalBinding,omitempty" yaml:"allowLocalBinding,omitempty"`
	AllowedMachServices []string             `json:"allowedMachServices,omitempty" yaml:"allowedMachServices,omitempty"`
	HTTPProxyPort       *int                 `json:"httpProxyPort,omitempty" yaml:"httpProxyPort,omitempty"`
	SOCKSProxyPort      *int                 `json:"socksProxyPort,omitempty" yaml:"socksProxyPort,omitempty"`
}

type SandboxCommandPolicy struct {
	SandboxListMarkers  `yaml:",inline"`
	ExcludedFromSandbox []string `json:"excludedFromSandbox,omitempty" yaml:"excludedFromSandbox,omitempty"`
	AllowUnsandboxed    *bool    `json:"allowUnsandboxed,omitempty" yaml:"allowUnsandboxed,omitempty"`
}

type SandboxCredentialsPolicy struct {
	SandboxListMarkers `yaml:",inline"`
	DeniedFiles        []string `json:"deniedFiles,omitempty" yaml:"deniedFiles,omitempty"`
	DeniedEnv          []string `json:"deniedEnv,omitempty" yaml:"deniedEnv,omitempty"`
	MaskedEnv          []string `json:"maskedEnv,omitempty" yaml:"maskedEnv,omitempty"`
}

type SandboxPlatformPolicy struct {
	AllowAppleEvents       *bool `json:"allowAppleEvents,omitempty" yaml:"allowAppleEvents,omitempty"`
	WeakerNestedIsolation  *bool `json:"weakerNestedIsolation,omitempty" yaml:"weakerNestedIsolation,omitempty"`
	WeakerNetworkIsolation *bool `json:"weakerNetworkIsolation,omitempty" yaml:"weakerNetworkIsolation,omitempty"`
}

// SandboxDispatchPolicy bounds Git Agent submission and retry behavior.
type SandboxDispatchPolicy struct {
	Paths       []string `json:"paths,omitempty" yaml:"paths,omitempty"`
	MaxAttempts int      `json:"maxAttempts,omitempty" yaml:"maxAttempts,omitempty"`
}

func (SandboxFilesystemAccess) JSONSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "string",
		Enum:        enumValues([]SandboxFilesystemAccess{SandboxFilesystemReadOnly, SandboxFilesystemWorkspaceWrite}),
		Description: "Native filesystem access granted to built-in provider tools",
	}
}

func (SandboxNetworkAccess) JSONSchema() *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "string",
		Enum: enumValues([]SandboxNetworkAccess{
			SandboxNetworkDisabled,
			SandboxNetworkRestricted,
			SandboxNetworkUnrestricted,
		}),
		Description: "Native network access granted to built-in provider tools",
	}
}

func nativeSandboxPolicySchema() *jsonschema.Schema {
	properties := jsonschema.NewProperties()
	properties.Set("required", booleanSchema("Fail when the provider-native sandbox is unavailable"))
	properties.Set("filesystem", sandboxFilesystemPolicySchema())
	properties.Set("network", sandboxNetworkPolicySchema())
	properties.Set("commands", sandboxCommandPolicySchema())
	properties.Set("credentials", sandboxCredentialsPolicySchema())
	properties.Set("platform", sandboxPlatformPolicySchema())
	return objectSchema("Provider-neutral native sandbox policy", properties)
}

func sandboxFilesystemPolicySchema() *jsonschema.Schema {
	properties := jsonschema.NewProperties()
	properties.Set("access", SandboxFilesystemAccess("").JSONSchema())
	properties.Set("writableRoots", stringArraySchema("Additional writable roots"))
	properties.Set("readableRoots", stringArraySchema("Additional readable roots"))
	properties.Set("deniedReadRoots", stringArraySchema("Roots built-in tools cannot read"))
	properties.Set("deniedWriteRoots", stringArraySchema("Roots built-in tools cannot write"))
	properties.Set("includeSystemTemp", booleanSchema("Include system temporary directories in writable roots"))
	setListMarkerSchemas(properties, "filesystem")
	return objectSchema("Filesystem isolation", properties)
}

func sandboxNetworkPolicySchema() *jsonschema.Schema {
	properties := jsonschema.NewProperties()
	properties.Set("access", SandboxNetworkAccess("").JSONSchema())
	properties.Set("allowedDomains", stringArraySchema("Allowed outbound domains; in substrate mode, hosts the backend's egress or policy must list"))
	properties.Set("deniedDomains", stringArraySchema("Denied outbound domains"))
	properties.Set("allowedUnixSockets", stringArraySchema("Allowed Unix-domain socket paths"))
	properties.Set("allowAllUnixSockets", booleanSchema("Allow every Unix-domain socket"))
	properties.Set("allowLocalBinding", booleanSchema("Allow binding local listening ports"))
	properties.Set("allowedMachServices", stringArraySchema("Allowed macOS Mach services"))
	properties.Set("httpProxyPort", portSchema("HTTP proxy port"))
	properties.Set("socksProxyPort", portSchema("SOCKS proxy port"))
	setListMarkerSchemas(properties, "network")
	return objectSchema("Network isolation", properties)
}

func sandboxCommandPolicySchema() *jsonschema.Schema {
	properties := jsonschema.NewProperties()
	properties.Set("excludedFromSandbox", stringArraySchema("Commands that run outside native process isolation"))
	properties.Set("allowUnsandboxed", booleanSchema("Allow a provider to request unsandboxed command execution"))
	setListMarkerSchemas(properties, "commands")
	return objectSchema("Command isolation", properties)
}

func sandboxCredentialsPolicySchema() *jsonschema.Schema {
	properties := jsonschema.NewProperties()
	properties.Set("deniedFiles", stringArraySchema("Credential files hidden from built-in tools"))
	properties.Set("deniedEnv", stringArraySchema("Environment variables removed from built-in tools"))
	properties.Set("maskedEnv", stringArraySchema("Environment variables masked in output"))
	setListMarkerSchemas(properties, "credentials")
	return objectSchema("Credential isolation", properties)
}

func sandboxPlatformPolicySchema() *jsonschema.Schema {
	properties := jsonschema.NewProperties()
	properties.Set("allowAppleEvents", booleanSchema("Allow macOS Apple Events"))
	properties.Set("weakerNestedIsolation", booleanSchema("Permit weaker isolation in nested environments"))
	properties.Set("weakerNetworkIsolation", booleanSchema("Permit weaker network isolation when proxy enforcement is unavailable"))
	return objectSchema("Platform-specific isolation", properties)
}

func sandboxDispatchPolicySchema() *jsonschema.Schema {
	properties := jsonschema.NewProperties()
	properties.Set("paths", stringArraySchema("Gitignore-style path policy for submitted changes"))
	properties.Set("maxAttempts", &jsonschema.Schema{
		Type:        "integer",
		Minimum:     json.Number("0"),
		Description: "Maximum Git Agent submit cycles",
	})
	return objectSchema("Git Agent dispatch policy", properties)
}

func objectSchema(description string, properties *orderedmap.OrderedMap[string, *jsonschema.Schema]) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:                 "object",
		Description:          description,
		Properties:           properties,
		AdditionalProperties: jsonschema.FalseSchema,
	}
}

func booleanSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "boolean", Description: description}
}

func stringArraySchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "array", Items: &jsonschema.Schema{Type: "string"}, Description: description}
}

func portSchema(description string) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:        "integer",
		Minimum:     json.Number("1"),
		Maximum:     json.Number("65535"),
		Description: description,
	}
}

func (p *NativeSandboxPolicy) Validate() error {
	if p == nil {
		return nil
	}
	if p.Filesystem != nil && !p.Filesystem.Access.Valid() {
		return fmt.Errorf("sandbox policy filesystem.access %q is invalid", p.Filesystem.Access)
	}
	if p.Network != nil {
		if !p.Network.Access.Valid() {
			return fmt.Errorf("sandbox policy network.access %q is invalid", p.Network.Access)
		}
		for name, port := range map[string]*int{"httpProxyPort": p.Network.HTTPProxyPort, "socksProxyPort": p.Network.SOCKSProxyPort} {
			if port != nil && (*port < 1 || *port > 65535) {
				return fmt.Errorf("sandbox policy network.%s must be between 1 and 65535", name)
			}
		}
	}
	return p.validateLists()
}

// onlyAllowsDomains reports whether a policy sets nothing but the domains its network allows, and
// how they merge.
func (p NativeSandboxPolicy) onlyAllowsDomains() bool {
	if p.Network != nil {
		network := *p.Network
		network.AllowedDomains = nil
		network.Patch, network.Within = maps.Clone(network.Patch), maps.Clone(network.Within)
		delete(network.Patch, "allowedDomains")
		delete(network.Within, "allowedDomains")
		if len(network.Patch)+len(network.Within) == 0 {
			network.SandboxListMarkers = SandboxListMarkers{}
		}
		if !reflect.ValueOf(network).IsZero() {
			return false
		}
		p.Network = nil
	}
	return reflect.ValueOf(p).IsZero()
}

// restrictsOnly reports whether a policy states at least one restriction and
// grants nothing: no extra roots or domains, no write access, no unsandboxed
// commands, and no demand that real isolation exist. Such a policy is already
// satisfied by a runtime with no built-in tools to isolate.
func (p *NativeSandboxPolicy) restrictsOnly() bool {
	if p == nil || (p.Required != nil && *p.Required) || p.Commands != nil || p.Platform != nil {
		return false
	}
	if fs := p.Filesystem; fs != nil &&
		(fs.Access == SandboxFilesystemWorkspaceWrite || len(fs.WritableRoots) > 0 || len(fs.ReadableRoots) > 0 || fs.IncludeSystemTemp != nil) {
		return false
	}
	if net := p.Network; net != nil && (net.Access == SandboxNetworkUnrestricted || len(net.AllowedDomains) > 0 ||
		len(net.AllowedUnixSockets) > 0 || net.AllowAllUnixSockets != nil || net.AllowLocalBinding != nil ||
		len(net.AllowedMachServices) > 0 || net.HTTPProxyPort != nil || net.SOCKSProxyPort != nil) {
		return false
	}
	return p.Filesystem != nil || p.Network != nil || p.Credentials != nil
}

func (p *SandboxDispatchPolicy) Validate() error {
	if p != nil && p.MaxAttempts < 0 {
		return fmt.Errorf("sandbox dispatch maxAttempts must be >= 0, got %d", p.MaxAttempts)
	}
	return nil
}
