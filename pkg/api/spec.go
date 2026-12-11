package api

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/flanksource/commons-db/shell"
)

// Spec is the complete, structured specification of one model/agent run — the
// canonical shape the CLI flags and saved config build, and that ai.Request +
// ai.Config project onto. Model/Budget derive from ai.Config; Prompt/Memory/
// Permissions/Setup derive from ai.Request.
//
// Runtime-only concerns (API key and the OnApproval callback) are deliberately
// excluded; they live in provider runtime config, not in this serializable
// domain object.
type Spec struct {
	Model       `json:",inline" yaml:",inline"`
	Explicit    FieldPresence `json:"-" yaml:"-"`
	Prompt      Prompt        `json:"prompt" yaml:"prompt"`
	Messages    []Message     `json:"messages,omitempty" yaml:"messages,omitempty" pretty:"-"`
	Budget      Budget        `json:"budget,omitempty" yaml:"budget,omitempty"`
	Memory      Memory        `json:"memory,omitempty" yaml:"memory,omitempty"`
	Permissions Permissions   `json:"permissions,omitempty" yaml:"permissions,omitempty"`
	// ToolPreferences is the serializable per-turn tool/group selection policy.
	// Executable tool handlers remain in Config.Tools.
	ToolPreferences ToolPreferences `json:"toolPreferences,omitempty" yaml:"toolPreferences,omitempty" pretty:"-"`
	// ToolPolicy is the ordered, last-match-wins rule list governing tool
	// authority. It supersedes ToolPreferences' flat exact-name map, but both are
	// accepted: ResolveDefinitions lowers the map through FromPreferences and
	// evaluates one list, so the two shapes cannot disagree about a tool.
	ToolPolicy   PermissionPolicy    `json:"toolPolicy,omitempty" yaml:"toolPolicy,omitempty" pretty:"-"`
	ToolApproval *ToolApprovalResume `json:"toolApproval,omitempty" yaml:"toolApproval,omitempty" pretty:"-"`
	// Tools are caller tools declared inline, keyed by name; each runs a script.
	Tools InlineTools  `json:"tools,omitempty" yaml:"tools,omitempty" pretty:"-"`
	Setup *shell.Setup `json:"setup,omitempty" yaml:"setup,omitempty"`

	// MCP selects tools from tool catalogs the calling host provides, keyed by
	// catalog name; see PromptMCP.
	MCP map[string]PromptMCP `json:"mcp,omitempty" yaml:"mcp,omitempty" pretty:"-"`

	// Sandbox selects the sandbox backend the run executes under. Absent = the
	// configured default, ultimately "none".
	Sandbox *SandboxRef `json:"sandbox,omitempty" yaml:"sandbox,omitempty"`

	// Workflow declares the generate→verify loop (verification + finalize) around
	// the run. Absent = single generation, no verification.
	Workflow *Workflow `json:"workflow,omitempty" yaml:"workflow,omitempty"`

	// Batch splits the run's input files into runs of batch.size files each.
	// Absent = every input file goes to one run.
	Batch *Batch `json:"batch,omitempty" yaml:"batch,omitempty"`

	// SessionID resumes an existing session. (ai.Request.SessionID)
	SessionID string `json:"sessionId,omitempty" yaml:"sessionId,omitempty" pretty:"label=Session"`

	// CLIArgs carries the "extra cmux args" (ClaudeCmuxOptions / CodexCmuxOptions)
	// keyed by their json field names — interactive CLI flags with no dedicated
	// Spec field. Ignored by non-cmux providers.
	CLIArgs map[string]any `json:"cliArgs,omitempty" yaml:"cliArgs,omitempty"`

	// Labels is the caller's own identification of this run, carried through to
	// the supervised process so an operator watching the task list can tell one
	// agent from another. Captain neither interprets nor requires any key; the
	// conventional ones a host sets are "title" (what the run is called),
	// "href" (where to read more about it) and whatever identifiers the host
	// tracks it by. Providers merge these with the runtime facts they own —
	// model, provider, mode, session — so the two never have to agree.
	Labels map[string]string `json:"labels,omitempty" yaml:"labels,omitempty"`

	// Variables is template data supplied as an ordinary layered default: a
	// host or preset layer contributes values, a prompt's input defaults and the
	// request's variables are layered over them, and the last layer naming a
	// variable owns it.
	Variables map[string]any `json:"variables,omitempty" yaml:"variables,omitempty" pretty:"-"`
}

type specMarshal struct {
	ModelFields `json:",inline" yaml:",inline"`
	Prompt      *Prompt             `json:"prompt,omitempty" yaml:"prompt,omitempty"`
	Messages    []Message           `json:"messages,omitempty" yaml:"messages,omitempty"`
	Budget      *Budget             `json:"budget,omitempty" yaml:"budget,omitempty"`
	Memory      *Memory             `json:"memory,omitempty" yaml:"memory,omitempty"`
	Permissions *Permissions        `json:"permissions,omitempty" yaml:"permissions,omitempty"`
	Preferences *ToolPreferences    `json:"toolPreferences,omitempty" yaml:"toolPreferences,omitempty"`
	ToolPolicy  PermissionPolicy    `json:"toolPolicy,omitempty" yaml:"toolPolicy,omitempty"`
	Approval    *ToolApprovalResume `json:"toolApproval,omitempty" yaml:"toolApproval,omitempty"`
	Tools       InlineTools         `json:"tools,omitempty" yaml:"tools,omitempty"`
	Setup       *shell.Setup        `json:"setup,omitempty" yaml:"setup,omitempty"`
	Sandbox     *SandboxRef         `json:"sandbox,omitempty" yaml:"sandbox,omitempty"`
	Workflow    *Workflow           `json:"workflow,omitempty" yaml:"workflow,omitempty"`
	Batch       *Batch              `json:"batch,omitempty" yaml:"batch,omitempty"`
	SessionID   string              `json:"sessionId,omitempty" yaml:"sessionId,omitempty"`
	CLIArgs     map[string]any      `json:"cliArgs,omitempty" yaml:"cliArgs,omitempty"`
	Labels      map[string]string   `json:"labels,omitempty" yaml:"labels,omitempty"`
	Variables   map[string]any      `json:"variables,omitempty" yaml:"variables,omitempty"`

	MCP map[string]PromptMCP `json:"mcp,omitempty" yaml:"mcp,omitempty"`
}

// IsEmpty reports whether v carries no instruction: every exported, serialized
// field is itself empty, recursively. It is the emptiness test the spec
// marshallers use, exported so callers layering configuration ask the struct
// definition rather than maintaining their own list of fields to check — a list
// that goes stale the moment a field is added.
//
// Two domain rules it already knows: a Tools block is empty iff it yields no
// policies, and an MCP block is empty iff it is not disabled and names no
// servers or modes. Fields tagged json:"-" or yaml:"-" are runtime state rather
// than configuration and do not count towards non-emptiness.
func IsEmpty(v any) bool {
	return isEmpty(reflect.ValueOf(v))
}

func isEmpty(value reflect.Value) bool {
	if !value.IsValid() {
		return true
	}
	for value.Kind() == reflect.Interface || value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return true
		}
		value = value.Elem()
	}
	if value.CanInterface() {
		switch typed := value.Interface().(type) {
		case Spec:
			if len(typed.Explicit) > 0 || len(typed.Model.Explicit) > 0 {
				return false
			}
		case Model:
			if len(typed.Explicit) > 0 {
				return false
			}
		case Tools:
			return len(typed.Policies()) == 0
		case MCP:
			return !typed.Disabled && len(typed.Servers) == 0 && len(typed.Modes) == 0
		}
	}
	switch value.Kind() {
	case reflect.Array:
		for i := range value.Len() {
			if !isEmpty(value.Index(i)) {
				return false
			}
		}
		return true
	case reflect.Map, reflect.Slice, reflect.String:
		return value.Len() == 0
	case reflect.Struct:
		exported := 0
		for i := range value.NumField() {
			field := value.Type().Field(i)
			if !field.IsExported() || field.Tag.Get("json") == "-" || field.Tag.Get("yaml") == "-" {
				continue
			}
			exported++
			if !isEmpty(value.Field(i)) {
				return false
			}
		}
		return exported > 0 || value.IsZero()
	default:
		return value.IsZero()
	}
}

func omitEmptyValue[T any](value T) *T {
	if isEmpty(reflect.ValueOf(value)) {
		return nil
	}
	return &value
}

func omitEmptyPointer[T any](value *T) *T {
	if isEmpty(reflect.ValueOf(value)) {
		return nil
	}
	return value
}

func (s Spec) marshalValue() specMarshal {
	return specMarshal{
		ModelFields: specModelWire(s.Model),
		Prompt:      omitEmptyValue(s.Prompt),
		Messages:    s.Messages,
		Budget:      omitEmptyValue(s.Budget),
		Memory:      omitEmptyValue(s.Memory),
		Permissions: omitEmptyValue(s.Permissions),
		Preferences: omitEmptyValue(s.ToolPreferences),
		ToolPolicy:  s.ToolPolicy,
		Approval:    omitEmptyPointer(s.ToolApproval),
		Tools:       s.Tools,
		Setup:       omitEmptyPointer(s.Setup),
		Sandbox:     omitEmptyPointer(s.Sandbox),
		Workflow:    omitEmptyPointer(s.Workflow),
		Batch:       s.Batch,
		SessionID:   s.SessionID,
		CLIArgs:     s.CLIArgs,
		Labels:      s.Labels,
		Variables:   s.Variables,
		MCP:         s.MCP,
	}
}

// Validate runs each component's validation, failing loud on the first error.
func (s Spec) Validate() error {
	if err := s.ValidateStructure(); err != nil {
		return err
	}
	if s.Sandbox != nil {
		if err := s.Sandbox.Validate(); err != nil {
			return fmt.Errorf("sandbox: %w", err)
		}
	}
	validateModel := s.Model.Validate
	if s.IsVerifyOnly() && len(s.Workflow.Verify.Prompts) == 0 {
		validateModel = s.ValidateOptions
	}
	if err := validateModel(); err != nil {
		return fmt.Errorf("model: %w", err)
	}
	if s.ToolApproval == nil && len(s.Messages) == 0 && !s.IsVerifyOnly() {
		if err := s.Prompt.Validate(); err != nil {
			return fmt.Errorf("prompt: %w", err)
		}
	}
	return nil
}

// IsVerifyOnly reports whether the spec has no prompt body but declares a
// verification — a verify-only run that skips generation and verifies the
// current state (e.g. scoring already-committed work).
func (s Spec) IsVerifyOnly() bool {
	return s.ToolApproval == nil && len(s.Messages) == 0 && s.Prompt.User == "" && len(s.Prompt.Attachments) == 0 && s.Workflow != nil && s.Workflow.Verify != nil
}

// ValidateRunnable refuses a spec that names neither work to generate nor work
// to verify — the one classification a run is allowed to make, so that a caller
// building the provider and the runner deciding whether to call it can never
// answer it differently.
//
// The shape this exists for is the near miss: attachments or a message history,
// no prompt body, and no workflow.verify. IsVerifyOnly says no (there is nothing
// to verify), while the runner's own "is the user prompt blank" test said yes —
// so the caller built a provider for a generating run, the runner skipped
// generation, no Verify hook voted, and the run reported a pass having done
// nothing at all. A run with no instruction is an error, never a quiet pass.
func (s Spec) ValidateRunnable() error {
	if s.IsVerifyOnly() || s.ToolApproval != nil || strings.TrimSpace(s.Prompt.User) != "" {
		return nil
	}
	return fmt.Errorf("a run needs something to do: prompt.user is empty and workflow.verify is not declared" +
		" (attachments and messages accompany a prompt, they do not stand in for one)")
}

func (s Spec) hasPromptBody() bool {
	return s.Prompt.User != "" || s.Prompt.System != "" || s.Prompt.AppendSystem != "" || len(s.Prompt.Attachments) > 0
}

// ValidateRequestMode rejects mixing canonical conversation history with the
// single-turn prompt body.
func (s Spec) ValidateRequestMode() error {
	if s.ToolApproval != nil && (len(s.Messages) > 0 || s.hasPromptBody()) {
		return fmt.Errorf("tool approval resume state, prompt body, and messages are mutually exclusive request modes")
	}
	if len(s.Messages) > 0 && s.hasPromptBody() {
		return fmt.Errorf("prompt body and messages are mutually exclusive request modes")
	}
	return nil
}

func (s Spec) Cwd() string {
	if s.Setup == nil {
		return ""
	}
	return s.Setup.Cwd
}

func (s *Spec) SetCwd(cwd string) {
	if s.Setup == nil {
		s.Setup = &shell.Setup{}
	}
	s.Setup.Cwd = cwd
}

func (s Spec) EnvMap() map[string]string {
	if s.Setup == nil || len(s.Setup.Env) == 0 {
		return nil
	}
	env := map[string]string{}
	for _, item := range s.Setup.Env {
		key, value, ok := strings.Cut(item, "=")
		if ok && key != "" {
			env[key] = value
		}
	}
	if len(env) == 0 {
		return nil
	}
	return env
}
