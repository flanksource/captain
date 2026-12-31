package cli

import (
	"net/http"

	"github.com/flanksource/captain/pkg/api"
	"github.com/flanksource/captain/pkg/session/deliver"
	"github.com/flanksource/clicky/rpc"
)

func addCaptainPromptRunPaths(spec *rpc.OpenAPISpec) {
	if spec.Paths == nil {
		spec.Paths = map[string]rpc.OpenAPIPath{}
	}
	spec.Paths["/api/v1/prompt/schema"] = rpc.OpenAPIPath{"get": {
		Tags: []string{"Prompts"}, Summary: "Prompt authoring schemas and runtime options", OperationID: "getPromptSchema",
		Responses: map[string]rpc.OpenAPIResponse{"200": jsonResponse(&rpc.OpenAPISchema{Type: "object"})},
	}}
	pathParameter := rpc.OpenAPIParameter{
		Name: "runId", In: "path", Required: true,
		Schema: &rpc.OpenAPISchema{Type: "string"},
	}
	spec.Paths["/api/captain/prompt/runs/{runId}"] = rpc.OpenAPIPath{
		"get": promptRunOperation("getPromptRun", "Get a prompt run snapshot", pathParameter, nil, jsonResponse(promptRunSnapshotSchema())),
	}
	spec.Paths["/api/captain/prompt/runs/{runId}/stream"] = rpc.OpenAPIPath{
		"get": promptRunOperation("streamPromptRun", "Stream prompt run events", pathParameter, nil, rpc.OpenAPIResponse{
			Description: "SSE events: run, entry, state, verify, workspace, done, and error",
			Content: map[string]rpc.OpenAPIMediaType{
				"text/event-stream": {Schema: &rpc.OpenAPISchema{Type: "string"}},
			},
		}),
	}
	spec.Paths["/api/captain/prompt/runs/{runId}/message"] = rpc.OpenAPIPath{
		"post": promptRunOperation("messagePromptRun", "Send or queue a prompt run message", pathParameter, chatMessageRequestBody(), jsonResponse(chatMessageResponseSchema())),
	}
	spec.Paths["/api/captain/prompt/runs/{runId}/interrupt"] = rpc.OpenAPIPath{
		"post": promptRunOperation("interruptPromptRun", "Pause the active prompt turn", pathParameter, nil, jsonResponse(statusSchema())),
	}
	spec.Paths["/api/captain/prompt/runs/{runId}/stop"] = rpc.OpenAPIPath{
		"post": promptRunOperation("stopPromptRun", "Stop the entire prompt run", pathParameter, nil, jsonResponse(statusSchema())),
	}
	spec.Paths["/api/captain/prompt/runs/{runId}/finish"] = rpc.OpenAPIPath{
		"post": promptRunOperation("finishPromptRun", "End an idle chat run as successful", pathParameter, nil, jsonResponse(statusSchema())),
	}
	answer := promptRunOperation("answerPromptRunApproval", "Answer a tool the run is waiting for approval on", pathParameter,
		approvalAnswerRequestBody(), jsonResponse(statusSchema()))
	answer.Parameters = append(answer.Parameters, rpc.OpenAPIParameter{Name: "approvalId", In: "path", Required: true, Schema: &rpc.OpenAPISchema{Type: "string"}})
	spec.Paths["/api/captain/prompt/runs/{runId}/approvals/{approvalId}"] = rpc.OpenAPIPath{"post": answer}
	spec.Paths["/api/captain/prompt/runs/{runId}/git"] = rpc.OpenAPIPath{
		"get": promptRunOperation("getPromptRunGit", "What the run changed in its working tree", pathParameter, nil, jsonResponse(&rpc.OpenAPISchema{Type: "object"})),
	}
	diff := promptRunOperation("getPromptRunGitDiff", "One patch of the run's changes: a changed path or a commit it made", pathParameter, nil, jsonResponse(&rpc.OpenAPISchema{
		Type: "object", Required: []string{"diff"},
		Properties: map[string]*rpc.OpenAPISchema{"diff": {Type: "string"}, "truncated": {Type: "boolean"}},
	}))
	for _, name := range []string{"path", "commit"} {
		diff.Parameters = append(diff.Parameters, rpc.OpenAPIParameter{Name: name, In: "query", Schema: &rpc.OpenAPISchema{Type: "string"}})
	}
	diff.Responses["410"] = rpc.OpenAPIResponse{Description: "The run's worktree was removed when it ended"}
	spec.Paths["/api/captain/prompt/runs/{runId}/git/diff"] = rpc.OpenAPIPath{"get": diff}
	spec.Paths["/api/captain/prompt/runs/{runId}/permission-mode"] = rpc.OpenAPIPath{
		"post": promptRunOperation("setPromptRunPermissionMode", "Switch the live prompt run's permission mode", pathParameter,
			permissionModeRequestBody(), jsonResponse(permissionModeResponseSchema())),
	}
	spec.Paths["/api/captain/prompt/runs/{runId}/model"] = rpc.OpenAPIPath{
		"post": promptRunOperation("setPromptRunModel", "Switch the live prompt run's model", pathParameter,
			chatModelRequestBody(), jsonResponse(chatModelResponseSchema())),
	}
	addCaptainSessionChatPaths(spec)
	addCaptainSessionReadPaths(spec)
}

// addCaptainSessionChatPaths documents SessionHandler's chat routes as a host
// mounts them at /api/v1/sessions.
func addCaptainSessionChatPaths(spec *rpc.OpenAPISpec) {
	session := rpc.OpenAPIParameter{
		Name: "id", In: "path", Required: true, Description: "Captain session id or provider session id",
		Schema: &rpc.OpenAPISchema{Type: "string"},
	}
	message := promptRunOperation("messageSession", "Continue a saved or active session", session, chatMessageRequestBody(), jsonResponse(sessionMessageResponseSchema()))
	view := rpc.OpenAPIParameter{Name: "view", In: "query", Description: "Select the embedded chat session queue.", Schema: &rpc.OpenAPISchema{Type: "string", Enum: []any{"chat"}}}
	message.Parameters = append(message.Parameters, view)
	message.Responses["409"] = worktreeUnavailableResponse()
	message.Responses["502"] = rpc.OpenAPIResponse{Description: "Live session delivery failed"}
	spec.Paths["/api/v1/sessions/{id}/message"] = rpc.OpenAPIPath{"post": message}
	spec.Paths["/api/v1/sessions/{id}/messages"] = rpc.OpenAPIPath{
		"get": promptRunOperation("listSessionMessages", "List the session's captain inbox with each message's delivery state", session, nil, jsonResponse(sessionMessagesSchema())),
	}
	metadata := promptRunOperation("putSessionMetadata", "Store a host's JSON metadata on the session under its owner name", session, &rpc.OpenAPIRequestBody{
		Required: true, Content: map[string]rpc.OpenAPIMediaType{"application/json": {Schema: &rpc.OpenAPISchema{Type: "object"}}},
	}, rpc.OpenAPIResponse{Description: "Stored"})
	delete(metadata.Responses, "200")
	delete(metadata.Responses, "202")
	metadata.Responses["204"] = rpc.OpenAPIResponse{Description: "Stored"}
	metadata.Parameters = append(metadata.Parameters, rpc.OpenAPIParameter{
		Name: "owner", In: "path", Required: true, Description: "Metadata namespace: lowercase letters, digits and dashes, e.g. gavel",
		Schema: &rpc.OpenAPISchema{Type: "string"},
	})
	spec.Paths["/api/v1/sessions/{id}/metadata/{owner}"] = rpc.OpenAPIPath{"put": metadata}
	state := promptRunOperation("getSessionChat", "Get the session's live chat run in this process", session, nil, jsonResponse(sessionChatSchema()))
	state.Parameters = append(state.Parameters, view)
	spec.Paths["/api/v1/sessions/{id}/chat"] = rpc.OpenAPIPath{"get": state}
	spec.Paths["/api/v1/sessions/{id}/interrupt"] = rpc.OpenAPIPath{
		"post": promptRunOperation("interruptSessionChat", "Pause the session's live chat turn", session, nil, jsonResponse(statusSchema())),
	}
	spec.Paths["/api/v1/sessions/{id}/permission-mode"] = rpc.OpenAPIPath{
		"post": promptRunOperation("setSessionChatPermissionMode", "Switch the session's live chat permission mode", session,
			permissionModeRequestBody(), jsonResponse(permissionModeResponseSchema())),
	}
	spec.Paths["/api/v1/sessions/{id}/model"] = rpc.OpenAPIPath{
		"post": promptRunOperation("setSessionChatModel", "Switch the session's live chat model", session,
			chatModelRequestBody(), jsonResponse(chatModelResponseSchema())),
	}
}

// ProviderConfigurationPaths describes the handlers mounted by RegisterProviderConfiguration.
func ProviderConfigurationPaths() map[string]rpc.OpenAPIPath {
	spec := &rpc.OpenAPISpec{}
	addCaptainProviderTokenPaths(spec)
	addCaptainProviderDefaultsPaths(spec)
	return spec.Paths
}

func providerParameter(token bool) rpc.OpenAPIParameter {
	var names []any
	for _, p := range api.Providers() {
		if token && p.VaultMode() == "" {
			continue
		}
		names = append(names, p.Name)
	}
	return rpc.OpenAPIParameter{Name: "provider", In: "path", Required: true,
		Schema: &rpc.OpenAPISchema{Type: "string", Enum: names}}
}

func addCaptainProviderTokenPaths(spec *rpc.OpenAPISpec) {
	if spec.Paths == nil {
		spec.Paths = map[string]rpc.OpenAPIPath{}
	}
	provider := providerParameter(true)
	tokenSchema := &rpc.OpenAPISchema{Type: "string", Format: "password", Extensions: map[string]any{"writeOnly": true}}
	request := func(required bool) *rpc.OpenAPIRequestBody {
		schema := &rpc.OpenAPISchema{Type: "object", Properties: map[string]*rpc.OpenAPISchema{"token": tokenSchema}}
		if required {
			schema.Required = []string{"token"}
		}
		return &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
			"application/json": {Schema: schema},
		}}
	}
	operation := func(id, summary string, body *rpc.OpenAPIRequestBody) rpc.OpenAPIOperation {
		return rpc.OpenAPIOperation{
			Tags: []string{"Provider credentials"}, Summary: summary, OperationID: id,
			Parameters: []rpc.OpenAPIParameter{provider}, RequestBody: body,
			Responses: map[string]rpc.OpenAPIResponse{
				"200": jsonResponse(providerTokenResponseSchema()),
				"400": {Description: "Invalid request"}, "403": {Description: "Local same-origin access required"},
				"422": {Description: "Credential rejected"}, "500": {Description: "Vault persistence failed"},
				"502": {Description: "Provider request failed"},
			},
		}
	}
	spec.Paths["/api/captain/ai/providers/{provider}/token"] = rpc.OpenAPIPath{
		"put": operation("saveProviderToken", "Validate and save a provider token", request(true)),
	}
	spec.Paths["/api/captain/ai/providers/{provider}/token/test"] = rpc.OpenAPIPath{
		"post": operation("testProviderToken", "Test a candidate or configured provider token", request(false)),
	}
}

func providerTokenResponseSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{Type: "object", Required: []string{"provider", "valid", "saved", "source", "maskedToken", "modelCount"}, Properties: map[string]*rpc.OpenAPISchema{
		"provider": {Type: "string"}, "valid": {Type: "boolean"}, "saved": {Type: "boolean"},
		"source": {Type: "string"}, "maskedToken": {Type: "string"}, "modelCount": {Type: "integer"},
	}}
}

func addCaptainProviderDefaultsPaths(spec *rpc.OpenAPISpec) {
	if spec.Paths == nil {
		spec.Paths = map[string]rpc.OpenAPIPath{}
	}
	provider := providerParameter(false)
	stringField := func() *rpc.OpenAPISchema { return &rpc.OpenAPISchema{Type: "string"} }
	defaultsRequest := &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
		"application/json": {Schema: &rpc.OpenAPISchema{
			Type: "object", Required: []string{"mode", "model", "effort"},
			Properties: map[string]*rpc.OpenAPISchema{"mode": stringField(), "model": stringField(), "effort": stringField(), "makeDefault": {Type: "boolean"}},
		}},
	}}
	defaultsResponse := &rpc.OpenAPISchema{
		Type: "object", Required: []string{"provider", "mode", "model", "effort", "active"},
		Properties: map[string]*rpc.OpenAPISchema{
			"provider": stringField(), "mode": stringField(), "model": stringField(),
			"effort": stringField(), "active": {Type: "boolean"},
		},
	}
	spec.Paths["/api/captain/ai/providers/{provider}/defaults"] = rpc.OpenAPIPath{"put": {
		Tags: []string{"Provider configuration"}, Summary: "Save provider runtime defaults", OperationID: "saveProviderDefaults",
		Parameters: []rpc.OpenAPIParameter{provider}, RequestBody: defaultsRequest,
		Responses: map[string]rpc.OpenAPIResponse{
			"200": jsonResponse(defaultsResponse), "400": {Description: "Invalid request"},
			"403": {Description: "Local same-origin access required"}, "422": {Description: "Defaults rejected"},
			"500": {Description: "Configuration persistence failed"},
		},
	}}
	activeRequest := &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
		"application/json": {Schema: &rpc.OpenAPISchema{
			Type: "object", Required: []string{"provider"}, Properties: map[string]*rpc.OpenAPISchema{"provider": stringField()},
		}},
	}}
	spec.Paths["/api/captain/ai/default-provider"] = rpc.OpenAPIPath{"put": {
		Tags: []string{"Provider configuration"}, Summary: "Select the provider for flagless runs", OperationID: "saveDefaultProvider",
		RequestBody: activeRequest, Responses: map[string]rpc.OpenAPIResponse{
			"200": jsonResponse(&rpc.OpenAPISchema{Type: "object", Required: []string{"provider"}, Properties: map[string]*rpc.OpenAPISchema{"provider": stringField()}}),
			"400": {Description: "Invalid request"}, "403": {Description: "Local same-origin access required"},
			"500": {Description: "Configuration persistence failed"},
		},
	}}
}

func addCaptainDisabledPaths(spec *rpc.OpenAPISpec) {
	if spec.Paths == nil {
		spec.Paths = map[string]rpc.OpenAPIPath{}
	}
	// The axes are DisabledSelections' own fields. "runtimes" carries objects
	// rather than strings because a runtime is the (provider, mode) pair — the
	// composite "backends" axis it replaces could not say which half it meant.
	axes := []string{"modes", "providers", "runtimes", "models", "efforts"}
	schema := func() *rpc.OpenAPISchema {
		properties := make(map[string]*rpc.OpenAPISchema, len(axes))
		for _, axis := range axes {
			item := &rpc.OpenAPISchema{Type: "string"}
			if axis == "runtimes" {
				item = &rpc.OpenAPISchema{Type: "object", Required: []string{"provider", "mode"}, Properties: map[string]*rpc.OpenAPISchema{
					"provider": {Type: "string"}, "mode": {Type: "string"},
				}}
			}
			properties[axis] = &rpc.OpenAPISchema{Type: "array", Items: item}
		}
		return &rpc.OpenAPISchema{Type: "object", Required: axes, Properties: properties}
	}
	spec.Paths["/api/captain/ai/disabled"] = rpc.OpenAPIPath{"put": {
		Tags: []string{"Provider configuration"}, Summary: "Replace the disabled modes, providers, runtimes, models and efforts",
		OperationID: "saveDisabledSelections",
		RequestBody: &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
			"application/json": {Schema: schema()},
		}},
		Responses: map[string]rpc.OpenAPIResponse{
			"200": jsonResponse(schema()), "400": {Description: "Invalid request"},
			"403": {Description: "Local same-origin access required"},
			"422": {Description: "Selection rejected"},
			"500": {Description: "Configuration persistence failed"},
		},
	}}
}

func addCaptainAdapterSchemaPaths(spec *rpc.OpenAPISpec) {
	if spec.Paths == nil {
		spec.Paths = map[string]rpc.OpenAPIPath{}
	}
	document := &rpc.OpenAPISchema{
		Type: "object", Required: []string{"id", "kind", "provider", "title", "description", "schema"},
		Properties: map[string]*rpc.OpenAPISchema{
			"id": {Type: "string"}, "kind": {Type: "string", Enum: []any{"execution", "configuration", "resource"}},
			"provider": {Type: "string"}, "mode": {Type: "string"}, "title": {Type: "string"},
			"description": {Type: "string"}, "schema": {Type: "object"},
		},
	}
	spec.Paths["/api/captain/ai/adapter-schemas"] = rpc.OpenAPIPath{"get": {
		Tags: []string{"Adapter schemas"}, Summary: "List native and portable resource schemas", OperationID: "listAdapterSchemas",
		Responses: map[string]rpc.OpenAPIResponse{
			"200": jsonResponse(&rpc.OpenAPISchema{Type: "array", Items: document}),
			"500": {Description: "Embedded adapter schema is invalid"},
		},
	}}
	addAdapterSchemaValidationPath(spec)
}

func promptRunOperation(
	id, summary string,
	parameter rpc.OpenAPIParameter,
	body *rpc.OpenAPIRequestBody,
	response rpc.OpenAPIResponse,
) rpc.OpenAPIOperation {
	return rpc.OpenAPIOperation{
		Tags: []string{"Prompt runs"}, Summary: summary, OperationID: id,
		Parameters: []rpc.OpenAPIParameter{parameter}, RequestBody: body,
		Responses: map[string]rpc.OpenAPIResponse{
			"202": response,
			"200": response,
			"400": {Description: "Invalid request"},
			"404": {Description: "Run or session not found"},
			"409": {Description: "Run state conflict"},
			"422": {Description: "Session cannot be resumed"},
			"500": {Description: "Provider operation failed"},
		},
	}
}

func jsonResponse(schema *rpc.OpenAPISchema) rpc.OpenAPIResponse {
	return rpc.OpenAPIResponse{
		Description: "Successful response",
		Content: map[string]rpc.OpenAPIMediaType{
			"application/json": {Schema: schema},
		},
	}
}

func chatMessageRequestBody() *rpc.OpenAPIRequestBody {
	return &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
		"application/json": {Schema: chatMessageRequestSchema()},
	}}
}

// approvalAnswerRequestBody is a RunApprovalAnswer.
func approvalAnswerRequestBody() *rpc.OpenAPIRequestBody {
	return &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
		"application/json": {Schema: &rpc.OpenAPISchema{
			Type: "object", Required: []string{"approved"},
			Properties: map[string]*rpc.OpenAPISchema{
				"approved": {Type: "boolean"}, "reason": {Type: "string"}, "updatedInput": {Type: "object"},
				"interrupt": {Type: "boolean"}, "scope": {Type: "string"}, "grants": {Type: "object"},
			},
		}},
	}}
}

// permissionModeRequestBody is a ChatPermissionModeRequest.
func permissionModeRequestBody() *rpc.OpenAPIRequestBody {
	return &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
		"application/json": {Schema: &rpc.OpenAPISchema{
			Type: "object", Required: []string{"mode"},
			Properties: map[string]*rpc.OpenAPISchema{"mode": permissionModeSchema()},
		}},
	}}
}

// permissionModeResponseSchema is a ChatPermissionModeResponse.
func permissionModeResponseSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{
		Type: "object", Required: []string{"runId", "permissionMode"},
		Properties: map[string]*rpc.OpenAPISchema{
			"runId": {Type: "string"}, "permissionMode": permissionModeSchema(),
		},
	}
}

// chatModelRequestBody is a ChatModelRequest.
func chatModelRequestBody() *rpc.OpenAPIRequestBody {
	return &rpc.OpenAPIRequestBody{Required: true, Content: map[string]rpc.OpenAPIMediaType{
		"application/json": {Schema: &rpc.OpenAPISchema{
			Type: "object", Required: []string{"model"},
			Properties: map[string]*rpc.OpenAPISchema{"model": {Type: "string", Description: "Another model of the run's provider"}},
		}},
	}}
}

// chatModelResponseSchema is a ChatModelResponse.
func chatModelResponseSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{
		Type: "object", Required: []string{"runId", "model"},
		Properties: map[string]*rpc.OpenAPISchema{"runId": {Type: "string"}, "model": {Type: "string"}},
	}
}

// sessionChatSchema is a SessionChat.
func sessionChatSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{
		Type: "object", Required: []string{"runId", "capabilities", "state"},
		Properties: map[string]*rpc.OpenAPISchema{
			"runId": {Type: "string"}, "capabilities": chatCapabilitiesSchema(),
			"state": {Type: "object", Properties: map[string]*rpc.OpenAPISchema{
				"status": {Type: "string"}, "turnId": {Type: "string"}, "revision": {Type: "string"}, "error": {Type: "string"},
				"unresolved": {Type: "array", Description: "Message IDs awaiting confirmation of provider receipt. These are excluded from automatic retries.", Items: &rpc.OpenAPISchema{Type: "string"}},
				"queued": {Type: "array", Items: &rpc.OpenAPISchema{Type: "object", Properties: map[string]*rpc.OpenAPISchema{
					"messageId": {Type: "string"}, "text": {Type: "string"}, "expiresAt": {Type: "string", Format: "date-time"},
				}}},
			}},
			"permissionMode":  permissionModeSchema(),
			"permissionModes": {Type: "array", Items: permissionModeSchema()},
		},
	}
}

func chatMessageRequestSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{
		Type: "object", Description: "Supply text for new messages. Steer and cancel reference an existing queued message by messageId.",
		Properties: map[string]*rpc.OpenAPISchema{
			"text": {Type: "string"}, "messageId": {Type: "string"},
			"delivery":       {Type: "string", Enum: []any{"queue", "steer", "cancel"}, Description: "Omit to steer a running turn when available and otherwise queue the follow-up."},
			"expectedTurnId": {Type: "string", Description: "Required for explicit steering. Automatic delivery queues if this turn has ended."},
			"expiresAt":      {Type: "string", Format: "date-time"},
			"model":          {Type: "string", Description: liveSettingDescription("model")}, "mode": {Type: "string"},
			"permissionMode": liveSettingSchema(permissionModeSchema(), "permission mode"),
			"worktree":       worktreeRecoverySchema(),
		},
	}
}

// liveSettingDescription documents a setting no live delivery channel can
// switch.
func liveSettingDescription(setting string) string {
	return "Applied to a resumed or attached chat run. A message delivered to a live external process runs under that process's current " +
		setting + "; naming any other " + setting + " is refused with a 409 before anything is sent"
}

func liveSettingSchema(schema *rpc.OpenAPISchema, setting string) *rpc.OpenAPISchema {
	schema.Description = liveSettingDescription(setting)
	return schema
}

func worktreeRecoverySchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{Type: "string", Enum: []any{string(WorktreeRecoveryNew), string(WorktreeRecoveryHead)}}
}

// worktreeUnavailableResponse is the 409 a resume answers when its worktree and
// branch are both gone: the refusal and the WorktreeUnavailable offer.
func worktreeUnavailableResponse() rpc.OpenAPIResponse {
	return rpc.OpenAPIResponse{
		Description: "Session state conflict. Most conflicts (run not ready for a message, run terminal, ambiguous session id) answer text/plain; a resume whose worktree and branch are gone answers JSON carrying the recoveries it may retry with",
		Content: map[string]rpc.OpenAPIMediaType{"text/plain": {Schema: &rpc.OpenAPISchema{Type: "string"}}, "application/json": {Schema: &rpc.OpenAPISchema{
			Type: "object", Required: []string{"error"},
			Properties: map[string]*rpc.OpenAPISchema{
				"error": {Type: "string"},
				"worktree": {
					Type: "object", Required: []string{"path", "branch", "recoveries"},
					Properties: map[string]*rpc.OpenAPISchema{
						"path": {Type: "string"}, "branch": {Type: "string"}, "head": {Type: "string"},
						"recoveries": {Type: "array", Items: worktreeRecoverySchema()},
					},
				},
			},
		}}},
	}
}

func permissionModeSchema() *rpc.OpenAPISchema {
	modes := make([]any, 0, len(api.AllPermissionModes()))
	for _, mode := range api.AllPermissionModes() {
		modes = append(modes, string(mode))
	}
	return &rpc.OpenAPISchema{Type: "string", Enum: modes}
}

func chatMessageResponseSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{
		Type: "object", Required: []string{"runId", "messageId", "status", "capabilities"},
		Properties: map[string]*rpc.OpenAPISchema{
			"runId": {Type: "string"}, "messageId": {Type: "string"},
			"status":       {Type: "string", Enum: []any{"steered", "queued", "started", "cancelled"}},
			"capabilities": chatCapabilitiesSchema(),
		},
	}
}

func sessionMessageResponseSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{OneOf: []*rpc.OpenAPISchema{
		chatMessageResponseSchema(),
		{
			Type: "object", Required: []string{"channel", "messageId", "status", "capabilities"},
			Properties: map[string]*rpc.OpenAPISchema{
				"channel":      {Type: "string", Enum: []any{string(deliver.ChannelControl), string(deliver.ChannelCodexSteer), string(deliver.ChannelClaudeSocket), string(deliver.ChannelWaiter), string(deliver.ChannelCodexQueue), string(deliver.ChannelCmuxMessage), string(deliver.ChannelInbox), string(deliver.ChannelHookContext), string(deliver.ChannelAmpThread)}},
				"messageId":    {Type: "string"},
				"status":       {Type: "string", Enum: []any{string(deliver.StatusSent), string(deliver.StatusDelivered), string(deliver.StatusQueued)}},
				"capabilities": chatCapabilitiesSchema(),
			},
		},
	}}
}

func sessionMessagesSchema() *rpc.OpenAPISchema {
	channels := []any{string(deliver.ChannelClaudeSocket), string(deliver.ChannelWaiter), string(deliver.ChannelHookContext),
		string(deliver.ChannelControl), string(deliver.ChannelCodexSteer), string(deliver.ChannelCodexQueue), string(deliver.ChannelCmuxMessage)}
	message := &rpc.OpenAPISchema{
		Type: "object", Required: []string{"id", "from", "text", "createdAt", "state"},
		Properties: map[string]*rpc.OpenAPISchema{
			"id":        {Type: "string"},
			"from":      {Type: "string"},
			"text":      {Type: "string"},
			"replyTo":   {Type: "string"},
			"createdAt": {Type: "string", Format: "date-time"},
			"state":     {Type: "string", Enum: []any{"queued", "delivered", "read"}},
			"delivery": {Type: "object", Properties: map[string]*rpc.OpenAPISchema{
				"channel": {Type: "string", Enum: channels},
				"at":      {Type: "string", Format: "date-time"},
			}},
			"readAt": {Type: "string", Format: "date-time"},
		},
	}
	return &rpc.OpenAPISchema{
		Type: "object", Required: []string{"messages"},
		Properties: map[string]*rpc.OpenAPISchema{"messages": {Type: "array", Items: message}},
	}
}

func chatCapabilitiesSchema() *rpc.OpenAPISchema {
	boolean := func() *rpc.OpenAPISchema { return &rpc.OpenAPISchema{Type: "boolean"} }
	return &rpc.OpenAPISchema{
		Type: "object",
		Properties: map[string]*rpc.OpenAPISchema{
			"interrupt": boolean(), "steer": boolean(), "followUp": boolean(), "resume": boolean(),
			"setPermissionMode": boolean(), "setModel": boolean(),
		},
	}
}

func statusSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{
		Type: "object", Required: []string{"status"},
		Properties: map[string]*rpc.OpenAPISchema{"status": {Type: "string"}},
	}
}

func promptRunSnapshotSchema() *rpc.OpenAPISchema {
	return &rpc.OpenAPISchema{
		Type: "object", Required: []string{"run", "entries", "done"},
		Properties: map[string]*rpc.OpenAPISchema{
			"run":       {Type: "object"},
			"entries":   {Type: "array", Items: &rpc.OpenAPISchema{Type: "object"}},
			"workspace": {Type: "object", Nullable: true},
			"state":     {Type: "object", Nullable: true},
			"done":      {Type: "boolean"},
			"summary":   {Type: "object", Nullable: true},
			"error":     {Type: "string"},
		},
	}
}

func handleCaptainOpenAPI(spec *rpc.OpenAPISpec, yaml bool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		var body []byte
		var err error
		if yaml {
			w.Header().Set("Content-Type", "application/yaml")
			body, err = spec.ToYAML()
		} else {
			w.Header().Set("Content-Type", "application/json")
			body, err = spec.ToJSON()
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	}
}
