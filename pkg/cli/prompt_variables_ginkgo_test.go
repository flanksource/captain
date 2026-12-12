package cli

import (
	"context"
	"os"
	"path/filepath"
	"testing/fstest"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/captainconfig"
	"github.com/flanksource/captain/pkg/runtimeprofiles"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("prompt variable defaulting layers", func() {
	const (
		hostName       = "gavel"
		hostExecutable = "/opt/gavel/bin/gavel"
		shipPrompt     = "---\nmodel: api:sonnet\ninput:\n  schema:\n    land?: string\n    method?: string\n    count?: integer\n" +
			"  default:\n    land: pr\n---\nShip with {{gavelExecutable}} land={{land}} method={{method}}"
	)
	hostLayer := api.HostSpecLayer(hostName, api.Spec{Variables: map[string]any{
		"gavelExecutable": hostExecutable, "land": "host-land", "method": "host-method",
	}})

	promptContext := func(content string, layers ...api.SpecLayer) (context.Context, string) {
		GinkgoHelper()
		captainconfig.SetPathForTesting(filepath.Join(GinkgoT().TempDir(), "captain.yaml"))
		DeferCleanup(captainconfig.SetPathForTesting, "")
		files := fstest.MapFS{"ship.prompt": &fstest.MapFile{Data: []byte(content)}}
		ctx := ContextWithPromptSources(context.Background(), PromptSources{FS: []PromptFS{{Label: "variables-test", FS: files}}, Layers: layers})
		catalog, err := runtimeprofiles.NewCatalog(runtimeprofiles.NewBuiltinSource())
		Expect(err).NotTo(HaveOccurred())
		ctx = ContextWithRuntimeCatalog(ctx, catalog)
		detail, err := InspectPrompt(ctx, GinkgoT().TempDir(), "ship")
		Expect(err).NotTo(HaveOccurred())
		return ctx, detail.ID
	}

	It("layers host < prompt defaults < request, letting an empty request value win", func() {
		detail := PromptDetail{
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{
				"land": map[string]any{"type": "string"}, "method": map[string]any{"type": "string", "default": "squash"},
				"dryRun": map[string]any{"type": "boolean", "default": true},
			}},
			InputDefault: map[string]any{"land": "pr"},
		}
		variables, err := defaultPromptVariables(detail, []api.SpecLayer{hostLayer}, map[string]any{"method": "rebase", "dryRun": false})
		Expect(err).NotTo(HaveOccurred())
		Expect(variables.Values).To(Equal(map[string]any{"gavelExecutable": hostExecutable, "land": "pr", "method": "rebase", "dryRun": false}))
	})

	It("names the offending field when the request breaks the input schema", func() {
		detail := PromptDetail{InputSchema: map[string]any{"type": "object", "properties": map[string]any{"count": map[string]any{"type": "integer"}}}}
		_, err := defaultPromptVariables(detail, nil, map[string]any{"count": "three"})
		Expect(err).To(MatchError(ContainSubstring("count")))
	})

	Describe("a strict input schema", func() {
		strict := PromptDetail{InputSchema: map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{"org": map[string]any{"type": "string"}},
		}}
		presetLayer := api.SpecLayer{Name: "preset", Source: api.SpecLayerSourcePreset, Scope: api.SpecLayerContext, Spec: api.Spec{Variables: map[string]any{"team": "platform"}}}

		It("passes undeclared host and preset variables through to the template data", func() {
			variables, err := defaultPromptVariables(strict, []api.SpecLayer{presetLayer, hostLayer}, map[string]any{"org": "acme"})
			Expect(err).NotTo(HaveOccurred())
			Expect(variables.Values).To(Equal(map[string]any{
				"org": "acme", "team": "platform", "gavelExecutable": hostExecutable, "land": "host-land", "method": "host-method",
			}))
		})

		Describe("declaring the host's variables through $ref and allOf", func() {
			referenced := PromptDetail{InputSchema: map[string]any{
				"type": "object", "required": []any{"org"}, "unevaluatedProperties": false,
				"allOf": []any{map[string]any{"$ref": "#/$defs/target"}},
				"$defs": map[string]any{"target": map[string]any{"properties": map[string]any{"org": map[string]any{"type": "string"}}}},
			}}
			hostOrg := func(org any) api.SpecLayer {
				return api.HostSpecLayer(hostName, api.Spec{Variables: map[string]any{"org": org, "gavelExecutable": hostExecutable}})
			}

			It("keeps the declared host variable for validation and passes the undeclared extra through", func() {
				variables, err := defaultPromptVariables(referenced, []api.SpecLayer{hostOrg("acme")}, nil)
				Expect(err).NotTo(HaveOccurred())
				Expect(variables.Values).To(Equal(map[string]any{"org": "acme", "gavelExecutable": hostExecutable}))
			})

			It("validates the declared host variable against its referenced type", func() {
				_, err := defaultPromptVariables(referenced, []api.SpecLayer{hostOrg(42)}, nil)
				Expect(err).To(MatchError(And(ContainSubstring("/org"), ContainSubstring("want string"))))
			})
		})

		DescribeTable("keeps a host variable a draft-07 dependencies keyword declares",
			func(dependencies map[string]any) {
				detail := PromptDetail{InputSchema: map[string]any{
					"$schema": "http://json-schema.org/draft-07/schema#", "type": "object",
					"properties":   map[string]any{"org": map[string]any{"type": "string"}},
					"dependencies": dependencies,
				}}
				layer := api.HostSpecLayer(hostName, api.Spec{Variables: map[string]any{"org": "acme", "team": "platform"}})
				variables, err := defaultPromptVariables(detail, []api.SpecLayer{layer}, map[string]any{"org": "acme"})
				Expect(err).NotTo(HaveOccurred(), "team must reach validation so the org dependency is met")
				Expect(variables.Values).To(HaveKeyWithValue("team", "platform"))
			},
			Entry("in array form", map[string]any{"org": []any{"team"}}),
			Entry("in schema form", map[string]any{"org": map[string]any{"allOf": []any{map[string]any{"required": []any{"team"}}}}}),
		)

		DescribeTable("still refuses an undeclared key the request supplies",
			func(layers []api.SpecLayer, supplied map[string]any) {
				_, err := defaultPromptVariables(strict, append([]api.SpecLayer{hostLayer}, layers...), supplied)
				Expect(err).To(MatchError(ContainSubstring("extra")))
			},
			Entry("as a request variable", nil, map[string]any{"org": "acme", "extra": "x"}),
			Entry("on the request spec", []api.SpecLayer{api.RequestSpecLayer("request", api.Spec{Variables: map[string]any{"extra": "x"}})}, map[string]any{"org": "acme"}),
		)
	})

	It("applies host and prompt defaults on the HTTP render path and records where each came from", func() {
		ctx, id := promptContext(shipPrompt, hostLayer)
		rendered, err := renderPrompt(ctx, id, PromptRenderRequest{Variables: map[string]any{"method": "rebase"}})
		Expect(err).NotTo(HaveOccurred())
		Expect(rendered.User).To(Equal("Ship with " + hostExecutable + " land=pr method=rebase"))
		Expect(rendered.Input.Variables).To(Equal(map[string]any{"gavelExecutable": hostExecutable, "land": "pr", "method": "rebase"}))
		provenance := rendered.Resolution.Provenance
		Expect(provenance["/variables/gavelExecutable"].Source.Name).To(Equal(hostName))
		Expect(provenance["/variables/land"].Source.Name).To(ContainSubstring("input defaults"))
		Expect(provenance["/variables/method"].Source.Name).To(Equal(requestVariablesLayer))
	})

	It("refuses a request that breaks the input schema on the HTTP render path", func() {
		ctx, id := promptContext(shipPrompt)
		_, err := renderPrompt(ctx, id, PromptRenderRequest{Variables: map[string]any{"count": "three"}})
		Expect(err).To(MatchError(ContainSubstring("count")))
	})

	It("renders a schemaless draft with undeclared variables untouched", func() {
		ctx, _ := promptContext(shipPrompt)
		rendered, err := renderPrompt(ctx, "", PromptRenderRequest{
			Content: "---\nmodel: api:sonnet\n---\nHello {{name}}", Variables: map[string]any{"name": "draft", "extra": true},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(rendered.User).To(Equal("Hello draft"))
	})

	It("refuses variables authored in prompt frontmatter", func() {
		ctx, _ := promptContext(shipPrompt)
		_, err := renderPrompt(ctx, "", PromptRenderRequest{Content: "---\nmodel: api:sonnet\nvariables:\n  land: pr\n---\nHello"})
		Expect(err).To(MatchError(ContainSubstring("input.default")))
	})

	It("hands every fan-out item the defaulted variables", func() {
		dir := GinkgoT().TempDir()
		path := filepath.Join(dir, "fan.prompt")
		content := "---\nmodel: api:sonnet\ninput:\n  schema:\n    land?: string\n  default:\n    land: pr\n" +
			"fanout:\n  exec: printf '%s' '[{\"name\":\"one\"}]'\n---\n{{item.name}} land={{land}}"
		Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
		ctx, _ := promptContext(shipPrompt)
		opts := AIPromptOptions{}
		opts.Spec = &api.Spec{}
		opts.Spec.SetCwd(dir)
		rendered, err := renderPromptCLI(ctx, path, opts, "", "")
		Expect(err).NotTo(HaveOccurred())
		children, err := expandPromptFanOut(ctx, rendered)
		Expect(err).NotTo(HaveOccurred())
		Expect(children).To(HaveLen(1))
		Expect(children[0].User).To(Equal("one land=pr"))
	})
})
