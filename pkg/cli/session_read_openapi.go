package cli

import "github.com/flanksource/clicky/rpc"

func addCaptainSessionReadPaths(spec *rpc.OpenAPISpec) {
	schema := rpc.SchemaForStruct(sessionReadResponse{})
	schema.Required = append(schema.Required, "detailSource")
	schema.Properties["detailAvailable"].Description = "Whether transcript or prompt content is available. False preserves session metadata and other facets."
	schema.Properties["detailSource"].Description = "Source provenance for messages, prompt, turns, usage and approvals."
	spec.Paths["/api/captain/sessions/{id}"] = rpc.OpenAPIPath{"get": {
		Tags: []string{"Sessions"}, Summary: "Get a unified session and its transcript availability", OperationID: "getSession",
		Parameters: []rpc.OpenAPIParameter{
			{Name: "id", In: "path", Required: true, Description: "Captain session UUID or provider session ID. The response id is the canonical Captain UUID.", Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "tail", In: "query", Description: "Return the newest N messages. The default window is the most recent 100 messages.", Schema: &rpc.OpenAPISchema{Type: "integer"}},
			{Name: "offset", In: "query", Schema: &rpc.OpenAPISchema{Type: "integer"}},
			{Name: "limit", In: "query", Description: "Maximum messages per page, from 1 to 256.", Schema: &rpc.OpenAPISchema{Type: "integer"}},
			{Name: "before", In: "query", Description: "Return the most recent page before this message id.", Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "after", In: "query", Description: "Replay messages after this message id when following without a changelog cursor.", Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "cursor", In: "query", Description: "Follow transcript changes after this opaque changelog cursor.", Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "Last-Event-ID", In: "header", Description: "Resume following after this SSE event id. Takes precedence over cursor.", Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "X-Change-Checkpoint", In: "header", Description: "Send 1 to include an X-Change-Cursor response header for the transcript snapshot.", Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "follow", In: "query", Description: "Follow session changes over SSE", Schema: &rpc.OpenAPISchema{Type: "boolean"}},
		},
		Responses: map[string]rpc.OpenAPIResponse{
			"200": {Description: "Unified session, including metadata-only sessions, or an SSE stream", Content: map[string]rpc.OpenAPIMediaType{
				"application/json": {Schema: schema}, "text/event-stream": {Schema: &rpc.OpenAPISchema{Type: "string"}},
			}},
			"400": {Description: "Invalid transcript window"}, "404": {Description: "Session not found"},
			"409": {Description: "Ambiguous session identity or expired changelog cursor"}, "500": {Description: "Session read failed"},
		},
	}}
}
