// genschemas writes the published JSON Schemas at the repo root:
// captain.schema.json (~/.captain.yaml) and prompt.schema.json (.prompt
// frontmatter). Run it from the repo root with `task schemas:config`.
package main

import (
	"fmt"
	"os"

	"github.com/flanksource/captain/pkg/ai/prompt"
	"github.com/flanksource/captain/pkg/captainconfig"
)

func main() {
	for file, render := range map[string]func() ([]byte, error){
		"captain.schema.json": captainconfig.SchemaJSON,
		"prompt.schema.json":  prompt.FrontmatterSchemaJSON,
	} {
		data, err := render()
		if err != nil {
			fmt.Fprintf(os.Stderr, "render %s: %v\n", file, err)
			os.Exit(1)
		}
		if err := os.WriteFile(file, data, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "write %s: %v\n", file, err)
			os.Exit(1)
		}
	}
}
