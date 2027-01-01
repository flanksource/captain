package api

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/invopop/jsonschema"
	orderedmap "github.com/pb33f/ordered-map/v2"
)

// ListPatch says how a layer's list meets the list of the layers beneath it.
type ListPatch string

const (
	// ListPatchReplace takes the layer's list whole, as an unmarked list is.
	ListPatchReplace ListPatch = "replace"
	// ListPatchAppend adds the layer's list to the inherited one.
	ListPatchAppend ListPatch = "append"
	// ListPatchDefault takes the layer's list only when no layer beneath states one.
	ListPatchDefault ListPatch = "default"
)

var listPatches = []ListPatch{ListPatchReplace, ListPatchAppend, ListPatchDefault}

// SandboxListMarkers are a policy section's directives for merging its lists,
// after the $-prefixed directives of a Kubernetes strategic merge patch. Both
// are keyed by the name of a list in the same section.
type SandboxListMarkers struct {
	Patch map[string]ListPatch `json:"$patch,omitempty" yaml:"$patch,omitempty"`
	// Within bounds what a list may name, whichever layer states it. It grants
	// nothing itself. Bounds intersect, so a later layer can narrow one but never
	// widen or drop it.
	Within map[string][]string `json:"$within,omitempty" yaml:"$within,omitempty"`
}

// boundableSandboxLists are the lists that grant access, which $within can bound.
var boundableSandboxLists = map[string][]string{
	"filesystem": {"writableRoots", "readableRoots"},
	"network":    {"allowedDomains", "allowedUnixSockets", "allowedMachServices"},
	"commands":   {"excludedFromSandbox"},
}

// markedSections are the fields of a policy whose lists take markers, by name.
func markedSections() map[string]int {
	sections := map[string]int{}
	policy := reflect.TypeFor[NativeSandboxPolicy]()
	for i := range policy.NumField() {
		if field := policy.Field(i); field.Type.Elem().Kind() == reflect.Struct {
			if _, marked := field.Type.Elem().FieldByName("SandboxListMarkers"); marked {
				sections[jsonName(field)] = i
			}
		}
	}
	return sections
}

func jsonName(field reflect.StructField) string {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	return name
}

func sandboxMarkers(section reflect.Value) *SandboxListMarkers {
	return section.FieldByName("SandboxListMarkers").Addr().Interface().(*SandboxListMarkers)
}

// sandboxLists are the lists of a policy section, by name.
func sandboxLists(section reflect.Value) map[string]*[]string {
	lists := map[string]*[]string{}
	for i := range section.NumField() {
		if list, ok := section.Field(i).Addr().Interface().(*[]string); ok {
			lists[jsonName(section.Type().Field(i))] = list
		}
	}
	return lists
}

// mergeSandboxLists applies the list markers of base and override, two layers of
// one sandbox mode, to merged, their structural merge. The markers stay on the
// result, so it merges onto a layer beneath as its layers would have.
func mergeSandboxLists(merged *Spec, base, override Spec) {
	if merged.Sandbox == nil || base.Sandbox == nil || override.Sandbox == nil || base.Sandbox.Mode != override.Sandbox.Mode {
		return
	}
	for name, field := range markedSections() {
		lower, upper := policySection(base.Sandbox.Policy, field), policySection(override.Sandbox.Policy, field)
		lowerMarkers, upperMarkers := sandboxMarkers(lower), sandboxMarkers(upper)
		if reflect.ValueOf(*lowerMarkers).IsZero() && reflect.ValueOf(*upperMarkers).IsZero() {
			continue
		}
		within := intersectBounds(lowerMarkers.Within, upperMarkers.Within)
		if policySection(merged.Sandbox.Policy, field).IsZero() {
			// The override cleared the section, which clears its lists but not their bounds.
			if within != nil {
				boundSection(merged.Sandbox, field, within)
			}
			continue
		}
		target := policySection(merged.Sandbox.Policy, field)
		markers := SandboxListMarkers{Within: within}
		lowerLists, upperLists := sandboxLists(lower), sandboxLists(upper)
		for list, into := range sandboxLists(target) {
			path := "/sandbox/policy/" + name + "/" + list
			result := patchList(
				statedList{*lowerLists[list], lowerMarkers.Patch[list], base.Explicit[path]},
				statedList{*upperLists[list], upperMarkers.Patch[list], override.Explicit[path]})
			*into = result.values
			if result.stated() && len(result.values) == 0 {
				if merged.Explicit == nil {
					merged.Explicit = FieldPresence{}
				}
				merged.Explicit[path] = true
			}
			if result.patch != "" {
				if markers.Patch == nil {
					markers.Patch = map[string]ListPatch{}
				}
				markers.Patch[list] = result.patch
			}
		}
		*sandboxMarkers(target) = markers
	}
}

// boundSection gives ref's policy a section that states nothing but bounds.
func boundSection(ref *SandboxRef, field int, within map[string][]string) {
	if ref.Policy == nil {
		ref.Policy = &NativeSandboxPolicy{}
	}
	section := reflect.New(reflect.TypeFor[NativeSandboxPolicy]().Field(field).Type.Elem())
	sandboxMarkers(section.Elem()).Within = within
	reflect.ValueOf(ref.Policy).Elem().Field(field).Set(section)
}

// policySection is a policy's section by field index, empty when it has none.
func policySection(policy *NativeSandboxPolicy, field int) reflect.Value {
	if policy != nil {
		if section := reflect.ValueOf(policy).Elem().Field(field); !section.IsNil() {
			return section.Elem()
		}
	}
	return reflect.New(reflect.TypeFor[NativeSandboxPolicy]().Field(field).Type.Elem()).Elem()
}

// statedList is one layer's list, its marker, and whether it was authored even
// when empty.
type statedList struct {
	values   []string
	patch    ListPatch
	explicit bool
}

func (l statedList) stated() bool { return len(l.values) > 0 || l.explicit }

// patchList is the list upper's marker makes of the two, with the marker it
// carries to a layer beneath both.
func patchList(lower, upper statedList) statedList {
	out := upper
	switch {
	case !upper.stated(), upper.patch == ListPatchDefault && lower.stated():
		out = lower
	case upper.patch == ListPatchAppend && lower.stated():
		out = lower
		if lower.patch == ListPatchDefault {
			out.patch = ListPatchAppend
		}
		out.values = slices.Clone(lower.values)
		for _, value := range upper.values {
			if !slices.Contains(out.values, value) {
				out.values = append(out.values, value)
			}
		}
		return out
	}
	out.values = slices.Clone(out.values)
	return out
}

func intersectBounds(lower, upper map[string][]string) map[string][]string {
	if len(lower)+len(upper) == 0 {
		return nil
	}
	bounds := map[string][]string{}
	for list, values := range lower {
		bounds[list] = append([]string{}, values...)
	}
	for list, values := range upper {
		bound, bounded := bounds[list]
		if !bounded {
			bounds[list] = append([]string{}, values...)
			continue
		}
		bounds[list] = slices.DeleteFunc(bound, func(value string) bool { return !slices.Contains(values, value) })
	}
	return bounds
}

// validateLists refuses a marker that names no list it can apply to, and a list
// that names what its bound does not.
func (p *NativeSandboxPolicy) validateLists() error {
	sections := markedSections()
	for _, name := range sortedKeys(sections) {
		section := policySection(p, sections[name])
		markers, lists := sandboxMarkers(section), sandboxLists(section)
		for _, list := range sortedKeys(markers.Patch) {
			if _, ok := lists[list]; !ok {
				return fmt.Errorf("sandbox policy %s.$patch names %q, not one of its lists: %s", name, list, strings.Join(sortedKeys(lists), ", "))
			}
			if patch := markers.Patch[list]; !slices.Contains(listPatches, patch) {
				return fmt.Errorf("sandbox policy %s.$patch.%s must be replace, append or default, got %q", name, list, patch)
			}
		}
		for _, list := range sortedKeys(markers.Within) {
			if !slices.Contains(boundableSandboxLists[name], list) {
				return fmt.Errorf("sandbox policy %s.$within can't bound %q: it bounds lists that grant access (%s)", name, list, strings.Join(boundableSandboxLists[name], ", "))
			}
			for _, value := range *lists[list] {
				if !slices.Contains(markers.Within[list], value) {
					return fmt.Errorf("sandbox policy %s.%s names %q, which its $within does not list", name, list, value)
				}
			}
		}
	}
	return p.validateBoundToggles()
}

// validateBoundToggles refuses a setting that allows everything a bound limits.
func (p *NativeSandboxPolicy) validateBoundToggles() error {
	if p.Commands != nil && p.Commands.AllowUnsandboxed != nil && *p.Commands.AllowUnsandboxed {
		if _, bounded := p.Commands.Within["excludedFromSandbox"]; bounded {
			return fmt.Errorf("sandbox policy commands.allowUnsandboxed lets commands its $within does not list run unsandboxed")
		}
	}
	if p.Network == nil {
		return nil
	}
	if _, bounded := p.Network.Within["allowedDomains"]; bounded && p.Network.Access == SandboxNetworkUnrestricted {
		return fmt.Errorf("sandbox policy network.access unrestricted reaches domains its $within does not list")
	}
	if _, bounded := p.Network.Within["allowedUnixSockets"]; bounded && p.Network.AllowAllUnixSockets != nil && *p.Network.AllowAllUnixSockets {
		return fmt.Errorf("sandbox policy network.allowAllUnixSockets allows sockets its $within does not list")
	}
	return nil
}

// hasListMarkers reports whether any section of the policy carries a marker.
func (p *NativeSandboxPolicy) hasListMarkers() bool {
	for _, field := range markedSections() {
		if !reflect.ValueOf(*sandboxMarkers(policySection(p, field))).IsZero() {
			return true
		}
	}
	return false
}

// sandboxListPath is where a path of layer's sandbox policy lands in merged, and
// false when what it names gave way in the merge: an entry of an appended list
// or a bound moves to its value's merged position.
func sandboxListPath(path string, layer, beneath, merged Spec) (string, bool) {
	tokens := splitPath(path)
	if len(tokens) == 5 && tokens[0] == "sandbox" && tokens[3] == "$patch" {
		value, into := serializedField(reflect.ValueOf(layer), tokens), serializedField(reflect.ValueOf(merged), tokens)
		return path, into.IsValid() && into.Interface() == value.Interface()
	}
	if len(tokens) == 6 && tokens[0] == "sandbox" && tokens[3] == "$within" {
		return mergedEntryPath(path, layer, merged)
	}
	list, patch, ok := patchedList(path, layer, beneath)
	switch {
	case !ok || patch != ListPatchAppend && patch != ListPatchDefault:
		return path, true
	case patch == ListPatchDefault:
		return "", false
	case path == list:
		return path, true
	}
	inherited := serializedField(reflect.ValueOf(beneath), splitPath(list)).Interface().([]string)
	if slices.Contains(inherited, serializedField(reflect.ValueOf(layer), tokens).String()) {
		return "", false
	}
	return mergedEntryPath(path, layer, merged)
}

// mergedEntryPath is the path in merged of the list entry path names in layer.
func mergedEntryPath(path string, layer, merged Spec) (string, bool) {
	list := path[:strings.LastIndex(path, "/")]
	values := serializedField(reflect.ValueOf(merged), splitPath(list)).Interface().([]string)
	index := slices.Index(values, serializedField(reflect.ValueOf(layer), splitPath(path)).String())
	return fmtFieldIndex(list, index), index >= 0
}

// patchedList is the sandbox list a path is of or in, and the marker layer puts
// on it, when beneath states that list too.
func patchedList(path string, layer, beneath Spec) (string, ListPatch, bool) {
	tokens := splitPath(path)
	if len(tokens) < 4 || tokens[0] != "sandbox" || tokens[1] != "policy" ||
		layer.Sandbox == nil || beneath.Sandbox == nil || layer.Sandbox.Mode != beneath.Sandbox.Mode {
		return "", "", false
	}
	field, marked := markedSections()[tokens[2]]
	if !marked {
		return "", "", false
	}
	list := "/" + strings.Join(tokens[:4], "/")
	inherited, isList := sandboxLists(policySection(beneath.Sandbox.Policy, field))[tokens[3]]
	if !isList || len(*inherited) == 0 && !beneath.Explicit[list] {
		return "", "", false
	}
	return list, sandboxMarkers(policySection(layer.Sandbox.Policy, field)).Patch[tokens[3]], true
}

// setListMarkerSchemas adds the marker properties of a section whose lists are
// lists, of which $within can bound those boundable.
func setListMarkerSchemas(properties *orderedmap.OrderedMap[string, *jsonschema.Schema], section string) {
	patches, bounds := jsonschema.NewProperties(), jsonschema.NewProperties()
	for pair := properties.Oldest(); pair != nil; pair = pair.Next() {
		if pair.Value.Type != "array" {
			continue
		}
		patches.Set(pair.Key, &jsonschema.Schema{Type: "string", Enum: enumValues(listPatches)})
		if slices.Contains(boundableSandboxLists[section], pair.Key) {
			bounds.Set(pair.Key, stringArraySchema("The only values "+pair.Key+" may name"))
		}
	}
	properties.Set("$patch", objectSchema("How each list meets the one inherited from lower layers: replace it (the default), append to it, or default to this list only when none is inherited", patches))
	if bounds.Len() > 0 {
		properties.Set("$within", objectSchema("The only values each list may name, whichever layer states it; it grants nothing itself, and later layers can only narrow it", bounds))
	}
}
