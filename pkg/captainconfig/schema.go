package captainconfig

import (
	"encoding/json"
	"reflect"
	"time"

	"github.com/invopop/jsonschema"
)

// SchemaURL is where editors fetch the ~/.captain.yaml schema. Save writes it
// as a yaml-language-server modeline at the top of the file.
const SchemaURL = "https://raw.githubusercontent.com/flanksource/captain/main/captain.schema.json"

const schemaModeline = "# yaml-language-server: $schema=" + SchemaURL + "\n"

// JSONSchemaExtend leaves a backend open: its adapter settings are inlined
// beside kind and decoded only by the adapter.
func (SandboxBackend) JSONSchemaExtend(s *jsonschema.Schema) {
	s.AdditionalProperties = jsonschema.TrueSchema
	s.Required = []string{"kind"}
}

// SchemaJSON reflects Config into the JSON Schema committed as
// captain.schema.json (regenerate with `task schemas:config`). Property names
// follow the yaml tags, the names the file is written with.
func SchemaJSON() ([]byte, error) {
	r := &jsonschema.Reflector{
		FieldNameTag:               "yaml",
		RequiredFromJSONSchemaTags: true,
		Mapper: func(t reflect.Type) *jsonschema.Schema {
			if t == reflect.TypeOf(time.Duration(0)) {
				return &jsonschema.Schema{Type: "string", Description: "Go duration, e.g. 30s, 5m, 1h"}
			}
			return nil
		},
	}
	schema := r.Reflect(&Config{})
	schema.ID = SchemaURL
	schema.Title = "~/.captain.yaml"
	data, err := json.MarshalIndent(schema, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}
