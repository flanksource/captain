package api

import (
	"reflect"
	"sort"
	"strings"

	"github.com/flanksource/captain/pkg/api/registry"
	"github.com/flanksource/commons/merge"
)

// MergePolicy is the structural-merge policy for a Spec: Model's policy plus the
// spec's own indivisible values.
//
// Pointers to scalars are replaced rather than merged through, so an explicit
// zero (a *bool false, a *int 0) counts as set instead of being read as unset.
// Tool-approval resume state is indivisible: it is a snapshot of one suspended
// turn, and half of one snapshot layered over half of another describes no turn
// that ever happened. SandboxRef replacement is handled by Spec.Merge: equal
// modes merge their provider-neutral policy; changing modes replaces the whole
// boundary so settings cannot leak between isolation mechanisms.
func MergePolicy() merge.Policy {
	return registry.MergePolicy().With(merge.Policy{
		Replace: []any{
			(*bool)(nil),
			(*int)(nil),
			(*int64)(nil),
			(*uint)(nil),
			(*string)(nil),
			(*ToolApprovalResume)(nil),
			(*SandboxRef)(nil),
		},
	})
}

// Merge returns a copy of s with override's supplied fields taking precedence.
// A zero-valued field without explicit presence is "unset" and keeps
// s's value, so a base spec can supply defaults that an operation-specific spec
// selectively overrides:
//
//	resolved := base.Merge(operation)
//
// Merging is structural (see pkg/merge): scalars take the override when set,
// slices are replaced wholesale when the override's is non-empty, maps merge
// key-wise, and structs — including Setup, Workflow and Permissions.Tools behind
// their pointers — merge field by field, so setting one sub-field does not erase
// its siblings. Decoded explicit zero values, or fields marked by WithExplicit,
// replace inherited values, including false booleans and empty collections.
//
// A list tagged `patchStrategy:"merge" patchMergeKey:"<key>"` — Workflow.Commits,
// keyed by `on` — follows a Kubernetes strategic merge patch instead: elements
// sharing a key merge field by field, inherited elements the override does not
// name are kept, and new keys are added. Only an explicitly empty list (a
// decoded `"commits": []`) clears it. A commit stanza's implicit phase is
// resolved to run on both operands first, so the result always spells out `on`.
//
// The lists of a sandbox policy merge as its section's $patch and $within markers
// say (see SandboxListMarkers).
//
// Neither operand is mutated and the result shares no mutable memory with
// either, so a merged spec can be edited without reaching back into the config
// it inherited from.
func (s Spec) Merge(override Spec) Spec {
	s, override = s.withCommitPhases(), override.withCommitPhases()
	base := s
	s = s.withoutReplacedPresence(override)
	merged := merge.Apply(s, override, MergePolicy())
	if s.Sandbox != nil && override.Sandbox != nil && s.Sandbox.Mode == override.Sandbox.Mode {
		resolved := merge.Apply(*s.Sandbox, *override.Sandbox, MergePolicy())
		merged.Sandbox = &resolved
	}
	cloned := merge.Apply(Spec{}, override, MergePolicy())
	paths := make([]string, 0, len(override.explicitFields()))
	for path := range override.explicitFields() {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		tokens := splitPath(path)
		source := serializedField(reflect.ValueOf(cloned), tokens)
		if keyed, replaces := keyedListReplaces(tokens, source, true); !source.IsValid() || keyed && !replaces || blanksSubtree(source) {
			continue
		}
		target := serializedField(reflect.ValueOf(&merged).Elem(), splitPath(keyedPath(path, cloned, merged)))
		if target.IsValid() && target.CanSet() {
			target.Set(source)
		}
	}
	merged.Explicit = merged.keyedPresence(s, override)
	mergeSandboxLists(&merged, base, override)
	return merged
}

// blanksSubtree reports an explicit path that names a struct and supplies
// nothing inside it — a decoded `"permissions": {}` or `"budget": {}`.
//
// Such a path says "I mentioned this section", not "I am clearing it": every
// value the override actually supplied inside the section carries its own
// explicit path and replaces on its own, including a deliberately emptied
// collection like `"tools": {}`. Overwriting the merged struct with the zero one
// would instead drop every inherited sibling the override never named, which is
// how an empty object in a request used to erase a project's tool policy.
func blanksSubtree(source reflect.Value) bool {
	return source.Kind() == reflect.Struct && source.IsZero()
}

func (s Spec) withoutReplacedPresence(override Spec) Spec {
	s.Explicit = s.Explicit.Clone()
	s.Model.Explicit = s.Model.Explicit.Clone()
	explicit := override.explicitFields()
	for path := range override.Fields() {
		tokens := splitPath(path)
		value := serializedField(reflect.ValueOf(override), tokens)
		// Markers inside key-merged elements are re-addressed after the merge
		// (keyedPresence), and a key-merged list only replaces when emptied.
		if keyed, replaces := keyedListReplaces(tokens, value, explicit[path]); inKeyedElement(tokens) || keyed && !replaces {
			continue
		}
		if !replacesField(value) && path != "/toolApproval" && (path != "/sandbox" || s.Sandbox == nil || override.Sandbox == nil || s.Sandbox.Mode == override.Sandbox.Mode) {
			continue
		}
		for _, fields := range []FieldPresence{s.Explicit, s.Model.Explicit} {
			for previous := range fields {
				if previous == path || strings.HasPrefix(previous, path+"/") {
					delete(fields, previous)
				}
			}
		}
	}
	return s
}

func replacesField(value reflect.Value) bool {
	return value.IsValid() && (value.Kind() == reflect.Slice || value.Kind() == reflect.Map && value.Len() == 0 || value.Kind() == reflect.Pointer && value.IsNil())
}

// WithoutSession returns s stripped of everything that binds it to a prior
// conversation: the session to resume, pending tool-approval resume state, and
// canonical message history.
//
// Model, budget, permissions and setup are deliberately kept — a derived run
// inherits how to run, never what was already said. Use it wherever one run's
// spec seeds another that must reach its own conclusion: a verifier grading the
// work, a follow-up run continuing from an approved plan. Without it the derived
// run resumes into the session it was meant to judge or supersede.
func (s Spec) WithoutSession() Spec {
	s.SessionID = ""
	s.ToolApproval = nil
	s.Messages = nil
	return s.WithoutExplicit("/sessionId", "/toolApproval", "/messages")
}

// WithoutExplicit drops the presence markers at and beneath each root. A caller
// that clears a section must drop its markers too, or the codec is asked to
// serialize an explicit field whose value no longer exists.
func (s Spec) WithoutExplicit(roots ...string) Spec {
	s.Explicit = s.Explicit.Clone()
	s.Model.Explicit = s.Model.Explicit.Clone()
	for _, fields := range []FieldPresence{s.Explicit, s.Model.Explicit} {
		for path := range fields {
			for _, root := range roots {
				if path == root || strings.HasPrefix(path, root+"/") {
					delete(fields, path)
				}
			}
		}
	}
	return s
}
