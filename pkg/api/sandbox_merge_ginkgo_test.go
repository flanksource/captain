package api

import (
	"encoding/json"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"gopkg.in/yaml.v3"
)

// A layer's list replaces the one beneath it unless its section's $patch says to
// append or default, and $within bounds what any layer's list may name.
var _ = Describe("Merging sandbox policy lists", func() {
	network := func(fields string) Spec {
		GinkgoHelper()
		var spec Spec
		Expect(json.Unmarshal([]byte(`{"sandbox":{"mode":"native","policy":{"network":{`+fields+`}}}}`), &spec)).To(Succeed())
		return spec
	}
	layers := func(specs ...Spec) ResolveSpecOptions {
		out := make([]SpecLayer, len(specs))
		for i, spec := range specs {
			out[i] = SpecLayer{ID: string(rune('a' + i)), Name: string(rune('a' + i)), Scope: SpecLayerContext, Spec: spec}
		}
		return ResolveSpecOptions{Layers: out}
	}
	const appended, defaulted = `"$patch":{"allowedDomains":"append"}`, `"$patch":{"allowedDomains":"default"}`

	DescribeTable("combines the layers' lists as the later one marks",
		func(want []string, fields ...string) {
			specs := make([]Spec, len(fields))
			for i := range fields {
				specs[i] = network(fields[i])
			}
			fromBelow := specs[0]
			for _, spec := range specs[1:] {
				fromBelow = fromBelow.Merge(spec)
			}
			fromAbove := specs[len(specs)-1]
			for i := len(specs) - 2; i >= 0; i-- {
				fromAbove = specs[i].Merge(fromAbove)
			}
			Expect(fromBelow.Sandbox.Policy.Network.AllowedDomains).To(Equal(want))
			Expect(fromAbove.Sandbox.Policy.Network.AllowedDomains).To(ConsistOf(want), "merging the upper layers first comes to the same")
		},
		Entry("unmarked replaces", []string{"b"}, `"allowedDomains":["a"]`, `"allowedDomains":["b"]`),
		Entry("replace replaces", []string{"b"}, `"allowedDomains":["a"]`, `"allowedDomains":["b"],"$patch":{"allowedDomains":"replace"}`),
		Entry("append adds what is new", []string{"a", "b", "c"}, `"allowedDomains":["a","b"]`, `"allowedDomains":["b","c"],`+appended),
		Entry("append to no list is the list", []string{"b"}, `"access":"restricted"`, `"allowedDomains":["b"],`+appended),
		Entry("appends accumulate", []string{"a", "b", "c"}, `"allowedDomains":["a"]`, `"allowedDomains":["b"],`+appended, `"allowedDomains":["c"],`+appended),
		Entry("append to a default is a list of its own", []string{"a", "b", "c"}, `"allowedDomains":["a"]`, `"allowedDomains":["b"],`+appended, `"allowedDomains":["c"],`+appended),
		Entry("default gives way to a list beneath", []string{"a"}, `"allowedDomains":["a"]`, `"allowedDomains":["b"],`+defaulted),
		Entry("default fills an unstated list", []string{"b"}, `"access":"restricted"`, `"allowedDomains":["b"],`+defaulted),
		Entry("default gives way to a list cleared beneath", []string{}, `"allowedDomains":[]`, `"allowedDomains":["b"],`+defaulted),
		Entry("a default is replaced by a later list", []string{"c"}, `"access":"restricted"`, `"allowedDomains":["b"],`+defaulted, `"allowedDomains":["c"]`),
		Entry("a layer that states no list keeps the inherited one", []string{"a"}, `"allowedDomains":["a"]`, `"deniedDomains":["b"],`+appended),
		Entry("an authored empty list clears", []string{}, `"allowedDomains":["a"],`+appended, `"allowedDomains":[]`),
	)

	It("marks each list of a section separately", func() {
		merged := network(`"allowedDomains":["a"],"deniedDomains":["x"]`).Merge(network(`"allowedDomains":["b"],"deniedDomains":["y"],"$patch":{"deniedDomains":"append"}`))
		Expect(merged.Sandbox.Policy.Network).To(Equal(&SandboxNetworkPolicy{AllowedDomains: []string{"b"}, DeniedDomains: []string{"x", "y"}}))
	})

	It("leaves its operands alone and shares no memory with them", func() {
		encode := func(spec Spec) string {
			data, err := json.Marshal(spec)
			Expect(err).NotTo(HaveOccurred())
			return string(data)
		}
		base := network(`"allowedDomains":["a"],"$within":{"allowedDomains":["a","b"]}`)
		override := network(`"allowedDomains":["b"],` + appended)
		before := []string{encode(base), encode(override)}
		merged := base.Merge(override).Sandbox.Policy.Network
		merged.AllowedDomains[0], merged.Within["allowedDomains"][0] = "changed", "changed"
		Expect([]string{encode(base), encode(override)}).To(Equal(before))
	})

	DescribeTable("bounds every layer's list by $within",
		func(wantErr string, fields ...string) {
			specs := make([]Spec, len(fields))
			for i := range fields {
				specs[i] = network(fields[i])
			}
			composed, err := ComposeSpecLayers(layers(specs...))
			Expect(err).NotTo(HaveOccurred())
			err = composed.Spec.Sandbox.Validate()
			if wantErr == "" {
				Expect(err).NotTo(HaveOccurred())
				return
			}
			Expect(err).To(MatchError(ContainSubstring(wantErr)))
		},
		Entry("a later list inside it", "", `"$within":{"allowedDomains":["a","b"]}`, `"allowedDomains":["b"]`),
		Entry("a later list outside it", `network.allowedDomains names "c", which its $within does not list`, `"$within":{"allowedDomains":["a","b"]}`, `"allowedDomains":["c"]`),
		Entry("an appended entry outside it", `names "c"`, `"allowedDomains":["a"],"$within":{"allowedDomains":["a","b"]}`, `"allowedDomains":["c"],`+appended),
		Entry("a later bound can't widen it", `names "c"`, `"$within":{"allowedDomains":["a"]}`, `"allowedDomains":["c"],"$within":{"allowedDomains":["a","c"]}`),
		Entry("bounds with nothing in common allow nothing", `names "a"`, `"$within":{"allowedDomains":["a"]}`, `"$within":{"allowedDomains":["b"]}`, `"allowedDomains":["a"]`),
		Entry("an authored empty bound allows nothing", `names "a"`, `"$within":{"allowedDomains":[]}`, `"allowedDomains":["a"]`),
		Entry("emptying the markers keeps it", `names "c"`, `"$within":{"allowedDomains":["a"]}`, `"$within":{}`, `"allowedDomains":["c"]`),
		Entry("unrestricted access defeats it", `network.access unrestricted`, `"$within":{"allowedDomains":["a"]}`, `"access":"unrestricted"`),
		Entry("allowing every socket defeats it", `network.allowAllUnixSockets`, `"$within":{"allowedUnixSockets":["/a"]}`, `"allowAllUnixSockets":true`),
	)

	It("keeps a bound when a later layer clears the section", func() {
		var cleared Spec
		Expect(json.Unmarshal([]byte(`{"sandbox":{"mode":"native","policy":{"network":null}}}`), &cleared)).To(Succeed())
		merged := network(`"allowedDomains":["a"],"$within":{"allowedDomains":["a"]}`).Merge(cleared)
		Expect(merged.Sandbox.Policy.Network).To(Equal(&SandboxNetworkPolicy{SandboxListMarkers: SandboxListMarkers{Within: map[string][]string{"allowedDomains": {"a"}}}}))
	})

	It("drops a bound with the rest of the policy when the mode changes", func() {
		merged := network(`"$within":{"allowedDomains":["a"]}`).Merge(Spec{Sandbox: &SandboxRef{Mode: SandboxOff}})
		Expect(merged.Sandbox).To(Equal(&SandboxRef{Mode: SandboxOff}))
	})

	DescribeTable("refuses markers that can't apply",
		func(policy, want string) {
			var ref SandboxRef
			Expect(json.Unmarshal([]byte(`{"mode":"native","policy":`+policy+`}`), &ref)).To(Succeed())
			Expect(ref.Validate()).To(MatchError(ContainSubstring(want)))
		},
		Entry("an unknown strategy", `{"network":{"$patch":{"allowedDomains":"merge"}}}`, `network.$patch.allowedDomains must be replace, append or default, got "merge"`),
		Entry("an unknown list", `{"network":{"$patch":{"domains":"append"}}}`, `network.$patch names "domains", not one of its lists`),
		Entry("a scalar", `{"filesystem":{"$patch":{"access":"append"}}}`, `filesystem.$patch names "access"`),
		Entry("a bound on denials", `{"network":{"$within":{"deniedDomains":["a"]}}}`, `network.$within can't bound "deniedDomains"`),
		Entry("a bound on credentials", `{"credentials":{"$within":{"deniedEnv":["A"]}}}`, `credentials.$within can't bound "deniedEnv"`),
		Entry("unsandboxed commands beside a bound", `{"commands":{"allowUnsandboxed":true,"$within":{"excludedFromSandbox":["git"]}}}`, `commands.allowUnsandboxed`),
	)

	It("takes only the markers of allowedDomains in substrate mode", func() {
		ref := SandboxRef{Mode: SandboxSubstrate, Policy: &NativeSandboxPolicy{Network: &SandboxNetworkPolicy{SandboxListMarkers: SandboxListMarkers{
			Patch: map[string]ListPatch{"allowedDomains": ListPatchAppend}, Within: map[string][]string{"allowedDomains": {"a"}},
		}}}}
		Expect(ref.Validate()).To(Succeed())
		ref.Policy.Network.Patch["deniedDomains"] = ListPatchAppend
		Expect(ref.Validate()).To(MatchError(ContainSubstring("takes only network.allowedDomains")))
	})

	It("survives JSON and YAML, before and after a merge", func() {
		base := network(`"allowedDomains":["a"],"$within":{"allowedDomains":["a","b"],"allowedUnixSockets":[]}`)
		for _, spec := range []Spec{base, base.Merge(network(`"allowedDomains":["b"],` + appended)), base.Merge(network(`"allowedDomains":[]`)),
			network(`"access":"restricted"`).Merge(network(`"allowedDomains":["b"],` + defaulted)), base.Merge(network(`"$patch":{},"$within":{}`))} {
			asJSON, err := json.Marshal(spec)
			Expect(err).NotTo(HaveOccurred())
			var fromJSON, fromYAML Spec
			Expect(json.Unmarshal(asJSON, &fromJSON)).To(Succeed())
			asYAML, err := yaml.Marshal(spec)
			Expect(err).NotTo(HaveOccurred())
			Expect(yaml.Unmarshal(asYAML, &fromYAML)).To(Succeed())
			for _, decoded := range []Spec{fromJSON, fromYAML} {
				again, err := json.Marshal(decoded)
				Expect(err).NotTo(HaveOccurred())
				Expect(again).To(MatchJSON(asJSON))
			}
		}
	})

	It("attributes each entry to the layer that gave it", func() {
		composed, err := ComposeSpecLayers(layers(
			network(`"allowedDomains":["a"],"deniedDomains":["x"],"$within":{"allowedDomains":["z","a","b"]}`),
			network(`"allowedDomains":["a","b"],"deniedDomains":["y"],"$patch":{"allowedDomains":"append","deniedDomains":"default"},"$within":{"allowedDomains":["q","a","b"]}`)))
		Expect(err).NotTo(HaveOccurred())
		got := map[string]string{}
		for path, provenance := range composed.Provenance {
			if name, ok := strings.CutPrefix(path, "/sandbox/policy/network/"); ok {
				got[name] = provenance.Source.Name
			}
		}
		Expect(got).To(Equal(map[string]string{
			"allowedDomains": "b", "allowedDomains/0": "a", "allowedDomains/1": "b",
			"deniedDomains": "a", "deniedDomains/0": "a",
			"$within/allowedDomains": "b", "$within/allowedDomains/0": "b", "$within/allowedDomains/1": "b",
		}))
	})

	It("holds an approval to the bounds", func() {
		policy := NativeSandboxPolicy{
			Filesystem: &SandboxFilesystemPolicy{SandboxListMarkers: SandboxListMarkers{Within: map[string][]string{"writableRoots": {"/repo"}}}},
			Network:    &SandboxNetworkPolicy{SandboxListMarkers: SandboxListMarkers{Within: map[string][]string{"allowedDomains": {"a"}}}},
		}
		Expect(policy.GrantConflict(NativeSandboxPolicy{Filesystem: &SandboxFilesystemPolicy{WritableRoots: []string{"/repo/sub"}}, Network: &SandboxNetworkPolicy{AllowedDomains: []string{"a"}}})).To(Succeed())
		Expect(policy.GrantConflict(NativeSandboxPolicy{Filesystem: &SandboxFilesystemPolicy{WritableRoots: []string{"/other"}}})).To(MatchError(ContainSubstring(`granting "/other" goes beyond the policy's $within.writableRoots`)))
		Expect(policy.GrantConflict(NativeSandboxPolicy{Network: &SandboxNetworkPolicy{AllowedDomains: []string{"b"}}})).To(MatchError(ContainSubstring(`granting "b"`)))
		Expect(policy.GrantConflict(NativeSandboxPolicy{Network: &SandboxNetworkPolicy{Access: SandboxNetworkUnrestricted}})).To(MatchError(ContainSubstring("unrestricted")))
	})
})
