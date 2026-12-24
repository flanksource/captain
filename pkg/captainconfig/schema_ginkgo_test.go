package captainconfig

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api/registry"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	jsonschemav6 "github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

func compileConfigSchema() *jsonschemav6.Schema {
	data, err := SchemaJSON()
	Expect(err).NotTo(HaveOccurred())
	doc, err := jsonschemav6.UnmarshalJSON(bytes.NewReader(data))
	Expect(err).NotTo(HaveOccurred())
	compiler := jsonschemav6.NewCompiler()
	Expect(compiler.AddResource(SchemaURL, doc)).To(Succeed())
	schema, err := compiler.Compile(SchemaURL)
	Expect(err).NotTo(HaveOccurred())
	return schema
}

func yamlInstance(source []byte) any {
	var value any
	Expect(yaml.Unmarshal(source, &value)).To(Succeed())
	encoded, err := json.Marshal(value)
	Expect(err).NotTo(HaveOccurred())
	instance, err := jsonschemav6.UnmarshalJSON(bytes.NewReader(encoded))
	Expect(err).NotTo(HaveOccurred())
	return instance
}

var _ = Describe("~/.captain.yaml schema", func() {
	It("matches the committed captain.schema.json", func() {
		committed, err := os.ReadFile(filepath.Join("..", "..", "captain.schema.json"))
		Expect(err).NotTo(HaveOccurred(), "captain.schema.json missing; run `task schemas:config`")
		generated, err := SchemaJSON()
		Expect(err).NotTo(HaveOccurred())
		Expect(string(committed)).To(Equal(string(generated)), "captain.schema.json is stale; run `task schemas:config`")
	})

	It("writes the schema modeline first and validates every section Save writes", func() {
		path := filepath.Join(GinkgoT().TempDir(), ".captain.yaml")
		SetPathForTesting(path)
		DeferCleanup(SetPathForTesting, "")
		Expect(Save(Config{
			AI: AIDefaults{
				DefaultProvider: "anthropic",
				DefaultModel:    "agent:claude-sonnet-5",
				Providers:       map[string]ProviderDefaults{"anthropic": {Mode: "agent", Model: "claude-sonnet-5", ReasoningEffort: "high"}},
				Disabled:        DisabledSelections{Providers: []string{"gemini"}},
				BudgetUSD:       50,
				Timeout:         "180s",
				NoMCP:           true,
			},
			Prompts:     PromptDefaults{Dirs: []string{"prompts"}, SchemaRepair: SchemaRepairDefaults{Model: "claude-haiku-5", Mode: "api"}},
			Attachments: AttachmentDefaults{Directory: ".captain/attachments", MaxFiles: 4},
			Sandbox: SandboxDefaults{Default: "box", Backends: map[string]SandboxBackend{
				"box": {Kind: string(registry.SandboxDocker), Options: map[string]any{"image": "golang:1.25", "presets": []any{"golang"}}},
			}},
			Credentials: CredentialDefaults{RefreshMargin: 10 * time.Minute, Publish: []CredentialPublish{{Providers: []string{"claude"}, Directory: "/var/run/creds"}}},
			Runtime:     RuntimeDefaults{PresetDirs: []string{"presets"}},
			Chat:        ChatDefaults{Presets: []string{"Plan"}},
			Verify:      VerifyDefaults{FixtureRunner: []string{"gavel", "fixtures", "--stdin"}},
		})).To(Succeed())

		written, err := os.ReadFile(path)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.SplitN(string(written), "\n", 2)[0]).To(Equal("# yaml-language-server: $schema=" + SchemaURL))
		Expect(compileConfigSchema().Validate(yamlInstance(written))).To(Succeed())
		_, _, err = Load()
		Expect(err).NotTo(HaveOccurred())
	})

	It("rejects a misspelled key", func() {
		Expect(compileConfigSchema().Validate(yamlInstance([]byte("ai:\n  defaultProvidr: anthropic\n")))).NotTo(Succeed())
	})
})
