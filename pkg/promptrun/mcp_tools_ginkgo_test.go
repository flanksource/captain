package promptrun

import (
	"context"
	"errors"
	"net/http"
	"time"

	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/client/transport"
	"github.com/mark3labs/mcp-go/mcp"
	g "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/flanksource/captain/pkg/ai/callertools"
	"github.com/flanksource/captain/pkg/api"
	clickyentity "github.com/flanksource/clicky/entity"
)

// hostCatalog stands in for a host's in-process tool catalog (clicky's
// CobraToolProvider): its tools are built per ToolSet call and their handlers
// keep the values of the context the set was asked under, and it carries the
// permission model the host built it with.
type hostCatalog struct {
	calls  map[string][]map[string]any
	scoped map[string]any
	policy api.PermissionPolicy
}

type scopeKey struct{}

func (c *hostCatalog) ToolPolicy() api.PermissionPolicy     { return c.policy }
func (c *hostCatalog) Strategies() []api.PermissionStrategy { return nil }

func (c *hostCatalog) ToolSet(ctx context.Context) (api.ToolSet, error) {
	tool := func(name, method string, inputs ...string) api.ToolDefinition {
		properties := map[string]any{}
		for _, input := range inputs {
			properties[input] = map[string]any{"type": "string"}
		}
		return api.ToolDefinition{
			Name: name, Description: "catalog " + name,
			InputSchema: map[string]any{"type": "object", "properties": properties, "required": []any{inputs[0]}},
			Operation:   &clickyentity.RPCOperation{Name: name, Method: method, Path: "/api/" + name},
			Handler: func(_ context.Context, input map[string]any) (any, error) {
				c.calls[name] = append(c.calls[name], input)
				c.scoped[name] = ctx.Value(scopeKey{})
				return name + " ok", nil
			},
		}
	}
	referenced := tool("pr_comment", http.MethodPost, "number")
	// The referenced definition carries its own $defs (text: integer), which
	// must not shadow the document root's (text: string) that body points at;
	// and its anyOf is met by the pinned cwd, not by the caller.
	referenced.InputSchema = map[string]any{
		"$ref": "#/$defs/comment",
		"$defs": map[string]any{
			"text": map[string]any{"type": "string"},
			"comment": map[string]any{
				"type":       "object",
				"properties": map[string]any{"number": map[string]any{"type": "string"}, "body": map[string]any{"$ref": "#/$defs/text"}, "cwd": map[string]any{"type": "string"}},
				"required":   []any{"number", "cwd"},
				"anyOf":      []any{map[string]any{"required": []any{"cwd"}}, map[string]any{"required": []any{"body"}}},
				"$defs":      map[string]any{"text": map[string]any{"type": "integer"}},
			},
		},
	}
	return api.ToolSet{Definitions: []api.ToolDefinition{
		tool("pr_status", http.MethodGet, "cwd"),
		tool("pr_merge", http.MethodPost, "number", "auto", "cwd"),
		tool("pr_close", http.MethodPost, "number", "cwd"),
		referenced,
	}}, nil
}

var _ = g.Describe("MCP catalog tool binding", func() {
	const worktree = "/src/worktree"
	var catalog *hostCatalog
	var in Input
	g.BeforeEach(func() {
		catalog = &hostCatalog{calls: map[string][]map[string]any{}, scoped: map[string]any{}}
		in = Input{
			Resolved: api.ResolvedSpec{Spec: api.Spec{
				Model: api.Model{Name: "sonnet", Mode: api.ModeAgent}, Prompt: api.Prompt{User: "ship it"},
				MCP: map[string]api.PromptMCP{"gavel": {
					Set: map[string]any{"cwd": worktree},
					Tools: map[string]api.PromptMCPTool{
						"pr_status":     {Permission: api.ToolPolicyAsk},
						"pr_auto_merge": {Tool: "pr_merge", Set: map[string]any{"auto": "true"}, Permission: api.ToolPolicyAllow, Description: "Enable auto-merge"},
					},
				}},
			}},
			Catalogs: map[string]api.ToolProvider{"gavel": catalog},
			Timeout:  time.Minute,
		}
	})
	names := func(tools []api.ToolDefinition) []string {
		out := []string{}
		for _, tool := range tools {
			out = append(out, tool.Name)
		}
		return out
	}
	tool := func(name string) api.ToolDefinition {
		for _, definition := range in.Config.Tools {
			if definition.Name == name {
				return definition
			}
		}
		g.Fail("no bound tool " + name)
		return api.ToolDefinition{}
	}

	g.It("inherits the preset result budget and lets the prompt and catalog override it", func() {
		layers, err := api.RuntimePresetLayers(api.RuntimePresetResolveRequest{Selected: []string{"review"}, Presets: []api.RuntimePreset{{
			ID: "review", Name: "review", Scope: api.SpecLayerGlobal, Spec: api.RuntimePresetSpec{Budget: api.Budget{MaxResultTokens: 20}},
		}}})
		Expect(err).NotTo(HaveOccurred())
		for _, tc := range []struct{ prompt, catalog, want int }{{0, 0, 20}, {10, 0, 10}, {10, 5, 5}} {
			spec := in.Resolved.Spec
			spec.Budget.MaxResultTokens = tc.prompt
			selection := spec.MCP["gavel"]
			selection.MaxResultTokens = tc.catalog
			spec.MCP["gavel"] = selection
			in.Resolved, err = api.ResolveSpecLayers(api.ResolveSpecOptions{Layers: append(layers, api.PromptSpecLayer("review", spec))})
			Expect(err).NotTo(HaveOccurred())
			in.Config.Tools = nil
			Expect(bindMCPTools(context.Background(), &in)).To(Succeed())
			properties := tool("pr_status").InputSchema["properties"].(map[string]any)
			Expect(properties).To(HaveKeyWithValue("maxResultTokens", HaveKeyWithValue("maximum", tc.want)))
		}
		Expect(api.Budget{MaxResultTokens: -1}.Validate()).To(HaveOccurred())
	})

	g.It("withholds oversized handler errors using the per-call budget", func() {
		upstream := errors.New("upstream failure")
		definition := api.ToolDefinition{
			InputSchema: map[string]any{"properties": map[string]any{}},
			Handler:     func(context.Context, map[string]any) (any, error) { return nil, upstream },
		}
		Expect(limitCatalogResult(&definition, 4)).To(Succeed())
		_, err := definition.Handler(context.Background(), nil)
		Expect(err).To(BeIdenticalTo(upstream))
		_, err = definition.Handler(context.Background(), map[string]any{"maxResultTokens": 3})
		Expect(err).To(MatchError("tool error withheld: exceeds maxResultTokens"))
	})

	g.It("explains how to retry oversized results with celscript", func() {
		definition := api.ToolDefinition{InputSchema: map[string]any{"properties": map[string]any{"celscript": map[string]any{"type": "string"}}}, Handler: func(context.Context, map[string]any) (any, error) { return "large response", nil }}
		Expect(limitCatalogResult(&definition, 1)).To(Succeed())
		_, err := definition.Handler(context.Background(), nil)
		Expect(err).To(MatchError(ContainSubstring(`"celscript":"result`)))
	})

	g.It("bounds catalog results without forwarding the token budget", func() {
		sel := in.Resolved.Spec.MCP["gavel"]
		sel.MaxResultTokens = 10
		in.Resolved.Spec.MCP["gavel"] = sel
		Expect(bindMCPTools(context.Background(), &in)).To(Succeed())
		status := tool("pr_status")
		_, err := status.Handler(context.Background(), map[string]any{"maxResultTokens": float64(1)})
		Expect(err).To(MatchError(ContainSubstring("exceeds maxResultTokens")))
		for _, bad := range []any{0, 11, 1.5, "1"} {
			_, err = status.Handler(context.Background(), map[string]any{"maxResultTokens": bad})
			Expect(err).To(HaveOccurred())
		}
		data, err := status.Handler(context.Background(), nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(data).To(Equal("pr_status ok"))
		Expect(catalog.calls["pr_status"]).To(HaveLen(2))
		Expect(catalog.calls["pr_status"][0]).To(Equal(map[string]any{"cwd": worktree}))
	})
	g.It("exposes only the allowlisted catalog tools, after the host's own, with the prompt's policy per exposed name", func() {
		catalog.policy = api.PermissionPolicy{{ToolMatch: api.ToolMatch{Name: api.MatchPatterns{"pr_merge"}}, Policy: api.ToolPolicyAsk}}
		in.Config.Tools = []api.ToolDefinition{{Name: "host_tool", Handler: func(context.Context, map[string]any) (any, error) { return nil, nil }}}

		Expect(bindMCPTools(context.Background(), &in)).To(Succeed())

		Expect(names(in.Config.Tools)).To(Equal([]string{"host_tool", "pr_auto_merge", "pr_status"}))
		Expect(tool("pr_status").DefaultPermission).To(Equal(api.ToolPolicyAsk), "the prompt asks for a GET the catalog would allow")
		Expect(tool("pr_auto_merge").DefaultPermission).To(Equal(api.ToolPolicyAllow), "the prompt's allow wins over the catalog's ask rule")
		Expect(tool("pr_auto_merge").Description).To(Equal("Enable auto-merge"))
	})

	g.It("keeps the catalog's own answer for an entry that states no permission", func() {
		catalog.policy = api.PermissionPolicy{{ToolMatch: api.ToolMatch{Name: api.MatchPatterns{"pr_close"}}, Policy: api.ToolPolicyAllow}}
		in.Resolved.Spec.MCP["gavel"].Tools["close"] = api.PromptMCPTool{Tool: "pr_close"}

		Expect(bindMCPTools(context.Background(), &in)).To(Succeed())

		Expect(tool("close").DefaultPermission).To(Equal(api.ToolPolicyAllow))
	})

	g.It("forces the catalog and entry set onto every call of an alias and hides those inputs from its schema", func() {
		Expect(bindMCPTools(context.Background(), &in)).To(Succeed())

		alias := tool("pr_auto_merge")
		Expect(alias.InputSchema["properties"]).To(Equal(map[string]any{"number": map[string]any{"type": "string"}}))
		Expect(alias.InputSchema["required"]).To(Equal([]any{"number"}))
		Expect(alias.InputSchema["additionalProperties"]).To(BeFalse())
		_, err := alias.Handler(context.Background(), map[string]any{"number": "7"})
		Expect(err).NotTo(HaveOccurred())
		Expect(catalog.calls["pr_merge"]).To(Equal([]map[string]any{{"number": "7", "auto": "true", "cwd": worktree}}))
	})

	g.It("resolves a root $ref before exposing a catalog tool's inputs", func() {
		in.Resolved.Spec.MCP["gavel"].Tools["pr_comment"] = api.PromptMCPTool{Permission: api.ToolPolicyAllow}
		Expect(bindMCPTools(context.Background(), &in)).To(Succeed())

		exposed := tool("pr_comment")
		Expect(exposed.InputSchema).NotTo(HaveKey("$ref"))
		Expect(exposed.InputSchema["properties"]).To(Equal(map[string]any{
			"number": map[string]any{"type": "string"}, "body": map[string]any{"$ref": "#/$defs/text"},
		}))
		Expect(exposed.InputSchema["required"]).To(Equal([]any{"number"}))
		Expect(exposed.InputSchema["additionalProperties"]).To(BeFalse())
		_, err := exposed.Handler(context.Background(), map[string]any{"number": "7", "body": "lgtm"})
		Expect(err).NotTo(HaveOccurred(), "body resolves to the root's text definition, a string")
		_, err = exposed.Handler(context.Background(), map[string]any{"number": "8"})
		Expect(err).NotTo(HaveOccurred(), "the pinned cwd meets the root anyOf")
		Expect(catalog.calls["pr_comment"]).To(Equal([]map[string]any{
			{"number": "7", "body": "lgtm", "cwd": worktree}, {"number": "8", "cwd": worktree},
		}))
	})

	g.DescribeTable("refuses, before the catalog handler runs, a call the exposed schema does not accept",
		func(exposed string, input map[string]any, message string) {
			Expect(bindMCPTools(context.Background(), &in)).To(Succeed())
			_, err := tool(exposed).Handler(context.Background(), input)
			Expect(err).To(MatchError(ContainSubstring(message)))
			Expect(catalog.calls).To(BeEmpty())
		},
		g.Entry("a pinned key on an alias", "pr_auto_merge", map[string]any{"number": "7", "auto": "false"},
			`mcp catalog tool "pr_auto_merge" does not accept input "auto"`),
		g.Entry("a catalog-level pinned key on a plain entry", "pr_status", map[string]any{"cwd": "/elsewhere"},
			`mcp catalog tool "pr_status" does not accept input "cwd"`),
		g.Entry("a key the catalog tool never declared", "pr_auto_merge", map[string]any{"number": "7", "force": true},
			`mcp catalog tool "pr_auto_merge" does not accept input "force"`),
		g.Entry("a call missing a required input", "pr_auto_merge", map[string]any{},
			`missing property 'number'`),
		g.Entry("an input of the wrong type, as an approver's updated input could carry", "pr_auto_merge", map[string]any{"number": 7},
			`want string`),
	)

	g.DescribeTable("treats the catalog's deny as a ceiling and its ask as relaxable",
		func(catalogPolicy, entry api.ToolPolicy, expected api.ToolPolicy) {
			catalog.policy = api.PermissionPolicy{{ToolMatch: api.ToolMatch{Name: api.MatchPatterns{"pr_close"}}, Policy: catalogPolicy}}
			in.Resolved.Spec.MCP["gavel"].Tools["close"] = api.PromptMCPTool{Tool: "pr_close", Permission: entry}

			Expect(bindMCPTools(context.Background(), &in)).To(Succeed())

			if expected == api.ToolPolicyDeny {
				Expect(names(in.Config.Tools)).NotTo(ContainElement("close"))
				return
			}
			Expect(tool("close").DefaultPermission).To(Equal(expected))
		},
		g.Entry("a prompt allow relaxes a catalog ask", api.ToolPolicyAsk, api.ToolPolicyAllow, api.ToolPolicyAllow),
		g.Entry("a prompt ask narrows a catalog allow", api.ToolPolicyAllow, api.ToolPolicyAsk, api.ToolPolicyAsk),
		g.Entry("a prompt deny narrows a catalog allow", api.ToolPolicyAllow, api.ToolPolicyDeny, api.ToolPolicyDeny),
		g.Entry("an entry without permission keeps a catalog deny", api.ToolPolicyDeny, api.ToolPolicy(""), api.ToolPolicyDeny),
	)

	g.It("evaluates the catalog under the run's context, so its handlers keep that context's values", func() {
		ctx := context.WithValue(context.Background(), scopeKey{}, "ui-session")
		Expect(bindMCPTools(ctx, &in)).To(Succeed())

		_, err := tool("pr_status").Handler(context.Background(), map[string]any{})
		Expect(err).NotTo(HaveOccurred())
		Expect(catalog.scoped["pr_status"]).To(Equal("ui-session"))
	})

	g.It("namespaces an exposed name only where it collides with another tool", func() {
		in.Config.Tools = []api.ToolDefinition{{Name: "pr_status", Handler: func(context.Context, map[string]any) (any, error) { return nil, nil }}}

		Expect(bindMCPTools(context.Background(), &in)).To(Succeed())

		Expect(names(in.Config.Tools)).To(Equal([]string{"pr_status", "pr_auto_merge", "gavel_pr_status"}))
	})

	g.DescribeTable("refuses a selection the host's catalog cannot serve",
		func(mutate func(*Input), message string) {
			mutate(&in)
			Expect(bindMCPTools(context.Background(), &in)).To(MatchError(ContainSubstring(message)))
		},
		g.Entry("a catalog the host does not provide", func(in *Input) { in.Catalogs = nil },
			`mcp catalog "gavel" is not provided by this host`),
		g.Entry("a tool the catalog does not hold", func(in *Input) {
			in.Resolved.Spec.MCP["gavel"].Tools["pr_reopen"] = api.PromptMCPTool{Permission: api.ToolPolicyAsk}
		}, `mcp.gavel.tools.pr_reopen: catalog "gavel" has no tool "pr_reopen"`),
		g.Entry("a set key the catalog tool does not declare", func(in *Input) {
			in.Resolved.Spec.MCP["gavel"].Tools["pr_close"] = api.PromptMCPTool{Tool: "pr_close", Set: map[string]any{"force": true}}
		}, `mcp.gavel.tools.pr_close: set key "force" is not an input of catalog tool "pr_close"`),
		g.Entry("a prompt allow on a tool the catalog denies", func(in *Input) {
			catalogOf(in).policy = api.PermissionPolicy{{ToolMatch: api.ToolMatch{Name: api.MatchPatterns{"pr_merge"}}, Policy: api.ToolPolicyDeny}}
		}, `mcp.gavel.tools.pr_auto_merge: catalog "gavel" denies tool "pr_merge"; a prompt may narrow but never lift a host deny`),
		g.Entry("a prompt ask on a tool the catalog denies", func(in *Input) {
			catalogOf(in).policy = api.PermissionPolicy{{ToolMatch: api.ToolMatch{Name: api.MatchPatterns{"pr_status"}}, Policy: api.ToolPolicyDeny}}
		}, `mcp.gavel.tools.pr_status: catalog "gavel" denies tool "pr_status"`),
		g.Entry("a supplied provider that would never expose them", func(in *Input) { in.Provider = &bufferedOnlyProvider{} },
			"supplied Provider"),
	)

	g.It("refuses, before any model call, a catalog tool the prompt asks for when no broker can answer", func() {
		_, err := Preflight(in)
		Expect(err).To(MatchError(ContainSubstring("caller tools pr_status resolve to ask")))
	})

	g.It("serves the selected tools to a CLI agent over the caller-tool endpoint, asking only for the ask tool", func(ctx g.SpecContext) {
		var asked []string
		in.Config.OnApproval = func(_ context.Context, req api.ApprovalRequest) (api.ApprovalDecision, error) {
			asked = append(asked, req.Tool)
			return api.ApprovalDecision{Allow: true}, nil
		}
		Expect(bindMCPTools(ctx, &in)).To(Succeed())
		run, err := callertools.StartCLI(ctx, in.Config, in.Resolved.Spec)
		Expect(err).NotTo(HaveOccurred())
		g.DeferCleanup(run.Close)
		client := callerToolClient(ctx, run.Endpoint())
		g.DeferCleanup(client.Close)

		listed, err := client.ListTools(ctx, mcp.ListToolsRequest{})
		Expect(err).NotTo(HaveOccurred())
		served := map[string]mcp.Tool{}
		for _, tool := range listed.Tools {
			served[tool.Name] = tool
		}
		Expect(served).To(HaveLen(2))
		Expect(served["pr_auto_merge"].InputSchema.Properties).To(HaveKey("number"))
		Expect(served["pr_auto_merge"].InputSchema.Properties).NotTo(HaveKey("auto"))
		for name, arguments := range map[string]map[string]any{"pr_auto_merge": {"number": "7"}, "pr_status": {}} {
			request := mcp.CallToolRequest{}
			request.Params.Name, request.Params.Arguments = name, arguments
			result, err := client.CallTool(ctx, request)
			Expect(err).NotTo(HaveOccurred())
			Expect(result.IsError).To(BeFalse())
		}
		Expect(asked).To(Equal([]string{"pr_status"}))
		Expect(catalog.calls["pr_merge"]).To(Equal([]map[string]any{{"number": "7", "auto": "true", "cwd": worktree}}))
	}, g.SpecTimeout(10*time.Second))
})

func catalogOf(in *Input) *hostCatalog { return in.Catalogs["gavel"].(*hostCatalog) }

func callerToolClient(ctx context.Context, endpoint api.CallerToolEndpoint) *mcpclient.Client {
	channel, err := transport.NewStreamableHTTP(endpoint.URL, transport.WithHTTPHeaders(endpoint.Headers))
	Expect(err).NotTo(HaveOccurred())
	client := mcpclient.NewClient(channel)
	Expect(client.Start(ctx)).To(Succeed())
	request := mcp.InitializeRequest{}
	request.Params.ProtocolVersion = mcp.LATEST_PROTOCOL_VERSION
	request.Params.ClientInfo = mcp.Implementation{Name: "captain-test", Version: "1.0.0"}
	_, err = client.Initialize(ctx, request)
	Expect(err).NotTo(HaveOccurred())
	return client
}
