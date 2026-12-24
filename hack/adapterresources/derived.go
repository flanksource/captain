package main

import "github.com/flanksource/captain/pkg/adapters/presentation"

// claudeCodeRuntimes are providers whose cli mode runs Claude Code itself
// (RunsThroughClaudeCode), so their execution schema is Anthropic's CLI schema
// under their own provenance.
var claudeCodeRuntimes = []struct{ provider, description, implementation, version string }{
	{
		provider:       "subq",
		description:    "Native Claude Code CLI arguments used by Captain's SubQ CLI runtime, which routes Claude Code to SubQ through a loopback router.",
		implementation: "pkg/ai/provider/subq.go",
		version:        "24fbeee061b03db500b9fe954b186dccbf2b7607",
	},
}

func deriveClaudeCodeSchemas() {
	for _, runtime := range claudeCodeRuntimes {
		schema := readObject("pkg/adapters/anthropic/cli.schema.json")
		schema["title"] = presentation.Title(runtime.provider) + " CLI options"
		schema["description"] = runtime.description
		adapter := schema["x-captain-adapter"].(map[string]any)
		adapter["provider"] = runtime.provider
		adapter["sources"] = append(adapter["sources"].([]any), map[string]any{
			"kind": "implementation", "reference": runtime.implementation, "version": runtime.version,
		})
		writeObject("pkg/adapters/"+runtime.provider+"/cli.schema.json", schema)
	}
}
