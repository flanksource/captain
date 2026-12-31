package promptrun

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"

	"github.com/flanksource/captain/pkg/api"
)

const resultBudget = "maxResultTokens"

// Apply after projection so a large response can still be queried with CEL.
// Returning a clipped object could make incomplete evidence look authoritative.
func limitCatalogResult(tool *api.ToolDefinition, ceiling int) error {
	props, ok := tool.InputSchema["properties"].(map[string]any)
	if !ok || ceiling < 1 {
		return fmt.Errorf("maxResultTokens requires a positive limit and an object tool schema")
	}
	if _, exists := props[resultBudget]; exists {
		return fmt.Errorf("tool already declares %s", resultBudget)
	}
	help := "Retry with narrower filters or a smaller page."
	if _, supported := props["celscript"]; supported {
		help += ` Use celscript to reduce the result before it reaches the limit. For an object try {"celscript":"result.id"}. For a list try {"celscript":"rows.map(r, r.id)"}. Replace id with a field from the tool schema.`
	}
	props[resultBudget] = map[string]any{
		"type": "integer", "minimum": 1, "maximum": ceiling, "default": ceiling,
		"description": fmt.Sprintf("Optional lower result budget, up to %d estimated tokens (four JSON bytes each). Oversized results are withheld. %s", ceiling, help),
	}
	run := tool.Handler
	tool.Handler = func(ctx context.Context, input map[string]any) (any, error) {
		budget := ceiling
		if raw, ok := input[resultBudget]; ok {
			encoded, err := json.Marshal(raw)
			if err != nil {
				return nil, fmt.Errorf("maxResultTokens: %w", err)
			}
			budget, err = strconv.Atoi(string(encoded))
			if err != nil || budget < 1 || budget > ceiling {
				return nil, fmt.Errorf("maxResultTokens must be an integer from 1 to %d", ceiling)
			}
			input = maps.Clone(input)
			delete(input, resultBudget)
		}
		value, err := run(ctx, input)
		if err != nil {
			if (len(err.Error())+3)/4 > budget {
				return nil, fmt.Errorf("tool error withheld: exceeds maxResultTokens")
			}
			return nil, err
		}
		data, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("encode tool result: %w", err)
		}
		if tokens := (len(data) + 3) / 4; tokens > budget {
			return nil, fmt.Errorf("result of approximately %d tokens exceeds maxResultTokens (%d). The result was withheld to avoid truncation. %s", tokens, budget, help)
		}
		return value, nil
	}
	return nil
}
