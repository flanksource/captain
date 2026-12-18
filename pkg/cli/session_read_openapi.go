package cli

import (
	"github.com/flanksource/captain/pkg/aichat"
	"github.com/flanksource/captain/pkg/session"
	"github.com/flanksource/clicky/rpc"
)

func addCaptainSessionReadPaths(spec *rpc.OpenAPISpec) {
	spec.Paths["/api/captain/cache/session-picker"] = rpc.OpenAPIPath{"get": {
		Tags: []string{"Sessions"}, OperationID: "residentSessionPicker",
		Summary: "List compact session rows currently resident in L0, without loading history",
		Responses: map[string]rpc.OpenAPIResponse{"200": jsonResponse(&rpc.OpenAPISchema{
			Type: "array", Items: rpc.SchemaForStruct(SessionRecord{}),
		})},
	}}
	var parameters []rpc.OpenAPIParameter
	for _, name := range []string{"view", "source", "project", "q", "from", "before", "cursor", "limit", "all", "live"} {
		typ := "string"
		switch name {
		case "limit":
			typ = "integer"
		case "all", "live":
			typ = "boolean"
		}
		parameters = append(parameters, rpc.OpenAPIParameter{Name: name, In: "query", Schema: &rpc.OpenAPISchema{Type: typ}})
	}
	parameters[0].Schema.Enum = []any{"summary", "picker", "chat"}
	var throughput []rpc.OpenAPIParameter
	for _, p := range parameters {
		switch p.Name {
		case "source", "project", "q", "limit", "all":
			throughput = append(throughput, p)
		}
	}
	spec.Paths["/api/v1/sessions/throughput"] = rpc.OpenAPIPath{"get": {Tags: []string{"Sessions"}, OperationID: "sessionThroughput", Summary: "Group session throughput", Parameters: throughput, Responses: map[string]rpc.OpenAPIResponse{"200": jsonResponse(rpc.SchemaForStruct(SessionThroughputResult{}))}}}
	list := &rpc.OpenAPISchema{OneOf: []*rpc.OpenAPISchema{rpc.SchemaForStruct(SessionListResult{}), {Type: "array", Items: rpc.SchemaForStruct(aichat.Thread{})}}}
	spec.Paths["/api/v1/sessions"] = rpc.OpenAPIPath{"get": {Tags: []string{"Sessions"}, OperationID: "listSessions", Summary: "List sessions using summary, picker or chat projections", Parameters: parameters, Responses: map[string]rpc.OpenAPIResponse{"200": jsonResponse(list)}}}
	spec.Paths["/api/v1/sessions/changes"] = rpc.OpenAPIPath{"get": {
		Tags: []string{"Sessions"}, OperationID: "sessionChanges", Summary: "Follow session invalidations",
		Description: "Change keys are `/<id>` for a session update and `title/<id>` when its title changes. Read `/api/captain/cache/session-rows/{id}` for the current title.",
		Responses:   map[string]rpc.OpenAPIResponse{"200": {Description: "Session changes", Content: map[string]rpc.OpenAPIMediaType{"text/event-stream": {Schema: &rpc.OpenAPISchema{Type: "string"}}}}},
	}}
	schema := rpc.SchemaForStruct(sessionReadResponse{})
	resume := rpc.SchemaForStruct(sessionResumeResponse{})
	resume.Properties["view"].Enum = []any{"resume"}
	schema.Required = append(schema.Required, "detailSource")
	schema.Properties["detailAvailable"].Description = "Whether transcript or prompt content is available. False preserves session metadata and other facets."
	schema.Properties["detailSource"].Description = "Source provenance for messages, prompt, turns, usage and approvals."
	spec.Paths["/api/v1/sessions/{id}"] = rpc.OpenAPIPath{"patch": {
		Tags: []string{"Sessions"}, OperationID: "renameSession", Summary: "Rename a session by Captain UUID",
		Parameters:  []rpc.OpenAPIParameter{{Name: "id", In: "path", Required: true, Schema: &rpc.OpenAPISchema{Type: "string", Format: "uuid"}}},
		RequestBody: &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: &rpc.OpenAPISchema{Type: "object", Required: []string{"title"}, Properties: map[string]*rpc.OpenAPISchema{"title": {Type: "string"}}}}}},
		Responses:   map[string]rpc.OpenAPIResponse{"200": jsonResponse(&rpc.OpenAPISchema{Type: "object", Properties: map[string]*rpc.OpenAPISchema{"title": {Type: "string"}, "id": {Type: "string"}}}), "400": {Description: "Invalid title or UUID"}, "403": {Description: "Read-only context"}, "404": {Description: "Session not found"}},
	}, "get": {
		Tags: []string{"Sessions"}, Summary: "Get a unified session and its transcript availability", OperationID: "getSession",
		Parameters: []rpc.OpenAPIParameter{
			{Name: "id", In: "path", Required: true, Description: "Captain session UUID or provider session ID. The response id is the canonical Captain UUID.", Schema: &rpc.OpenAPISchema{Type: "string"}},
			{Name: "view", In: "query", Description: "Use thread for the paged session tree, chat for complete chat history or resume for identity and permission modes. Only the default and thread views support paging.", Schema: &rpc.OpenAPISchema{Type: "string", Enum: []any{"resume", "thread", "chat"}}},
			{Name: "tail", In: "query", Description: "Return the newest N messages. The default window is the most recent 100 messages. Paged responses include turn eventCount instead of nested event payloads.", Schema: &rpc.OpenAPISchema{Type: "integer"}},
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
			"200": {Description: "Unified session, resume information, or an SSE stream", Content: map[string]rpc.OpenAPIMediaType{
				"application/json": {Schema: &rpc.OpenAPISchema{OneOf: []*rpc.OpenAPISchema{schema, resume, rpc.SchemaForStruct(SessionGetResult{}), rpc.SchemaForStruct(session.Session{})}}}, "text/event-stream": {Schema: &rpc.OpenAPISchema{Type: "string"}},
			}},
			"400": {Description: "Invalid transcript window"}, "404": {Description: "Session not found"},
			"409": {Description: "Ambiguous session identity or expired changelog cursor"}, "500": {Description: "Session read failed"},
		},
	}}
}
