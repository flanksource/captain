package prompt

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	jsonschemav6 "github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

const repoRoot = "../../.."

func compileFrontmatterSchema() *jsonschemav6.Schema {
	data, err := FrontmatterSchemaJSON()
	Expect(err).NotTo(HaveOccurred())
	doc, err := jsonschemav6.UnmarshalJSON(bytes.NewReader(data))
	Expect(err).NotTo(HaveOccurred())
	compiler := jsonschemav6.NewCompiler()
	Expect(compiler.AddResource(FrontmatterSchemaURL, doc)).To(Succeed())
	schema, err := compiler.Compile(FrontmatterSchemaURL)
	Expect(err).NotTo(HaveOccurred())
	return schema
}

func frontmatterInstance(source string) any {
	var value any
	Expect(yaml.Unmarshal([]byte(source), &value)).To(Succeed())
	encoded, err := json.Marshal(value)
	Expect(err).NotTo(HaveOccurred())
	instance, err := jsonschemav6.UnmarshalJSON(bytes.NewReader(encoded))
	Expect(err).NotTo(HaveOccurred())
	return instance
}

var _ = Describe(".prompt frontmatter schema", func() {
	It("accepts zero and rejects negative catalog result budgets", func() {
		schema := compileFrontmatterSchema()
		const catalog = "model: sonnet\nmcp:\n  items:\n    tools: {read: allow}\n    maxResultTokens: "
		Expect(schema.Validate(frontmatterInstance(catalog + "0"))).To(Succeed())
		Expect(schema.Validate(frontmatterInstance(catalog + "-1"))).NotTo(Succeed())
	})

	It("matches the committed prompt.schema.json", func() {
		committed, err := os.ReadFile(filepath.Join(repoRoot, "prompt.schema.json"))
		Expect(err).NotTo(HaveOccurred(), "prompt.schema.json missing; run `task schemas:config`")
		generated, err := FrontmatterSchemaJSON()
		Expect(err).NotTo(HaveOccurred())
		Expect(string(committed)).To(Equal(string(generated)), "prompt.schema.json is stale; run `task schemas:config`")
	})

	// Frontmatter holding Handlebars is only YAML after rendering, so editors
	// and this test can check just the untemplated files.
	It("accepts the frontmatter of every untemplated committed .prompt file", func() {
		out, err := exec.Command("git", "-C", repoRoot, "ls-files", "*.prompt").Output()
		Expect(err).NotTo(HaveOccurred())
		files := strings.Fields(string(out))
		Expect(files).NotTo(BeEmpty())
		schema := compileFrontmatterSchema()
		validated := 0
		for _, file := range files {
			source, err := os.ReadFile(filepath.Join(repoRoot, file))
			Expect(err).NotTo(HaveOccurred())
			match := frontmatterRe.FindStringSubmatch(string(source))
			if match == nil || strings.Contains(match[1], "{{") {
				continue
			}
			validated++
			Expect(schema.Validate(frontmatterInstance(match[1]))).To(Succeed(), file)
		}
		Expect(validated).To(BeNumerically(">=", len(files)/2))
	})

	It("rejects a misspelled spec key", func() {
		Expect(compileFrontmatterSchema().Validate(frontmatterInstance("model: claude-sonnet-5\npermisions:\n  mode: plan\n"))).NotTo(Succeed())
	})
})
