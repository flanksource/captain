package api

import "context"

// ToolSet couples executable definitions with their optional canonical frontend
// catalog rows. When Catalog is empty it is projected from Definitions.
type ToolSet struct {
	Definitions []ToolDefinition
	Catalog     []ToolCatalogEntry
}

// ToolProvider loads an application or MCP tool set for the context it is
// asked under; a provider's handlers may keep that context's values. It is the
// shape a chat session's tools and a host's prompt tool catalogs share.
type ToolProvider interface {
	ToolSet(context.Context) (ToolSet, error)
}
