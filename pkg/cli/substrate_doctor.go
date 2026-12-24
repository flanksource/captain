package cli

import (
	"fmt"
	"strings"

	"github.com/flanksource/captain/pkg/sandbox/substraterun"
	"github.com/flanksource/clicky/api"
)

type SubstrateChecks []substraterun.Check

func (checks SubstrateChecks) Pretty() api.Text {
	var t api.Text
	var backend string
	for _, row := range checks {
		if backend != row.Backend {
			if backend != "" {
				t = t.NewLine().NewLine()
			}
			backend = row.Backend
			t = t.Append("Substrate · "+backend, "font-bold text-blue-600")
		}
		mark, style := "✓", "text-green-600"
		switch row.Status {
		case "failed":
			mark, style = "✗", "text-red-600"
		case "warning", "unavailable":
			mark, style = "!", "text-yellow-600"
		case "info":
			mark, style = "·", "text-gray-500"
		}
		t = t.NewLine().Append("  "+mark+" ", style).Append(fmt.Sprintf("%-25s ", row.Check), "font-medium")
		if row.Status == "unavailable" {
			t = t.Append("Unavailable · ", style)
		}
		if row.Limit != nil {
			used := min(10, max(0, int(row.Limit.Used/10)))
			t = t.Append(strings.Repeat("━", used), style).Append(strings.Repeat("─", 10-used), "text-gray-500").Space().Append(row.Detail)
		} else if len(row.Models) > 0 {
			t = t.Append(fmt.Sprintf("%d", len(row.Models)), "font-bold")
			line := ""
			for _, id := range row.Models {
				if line != "" && len(line)+len(id) > 72 {
					t = t.NewLine().Append("      "+strings.TrimSpace(line), "text-gray-500")
					line = ""
				}
				line += id + "  "
			}
			t = t.NewLine().Append("      "+strings.TrimSpace(line), "text-gray-500")
		} else {
			t = t.Append(row.Detail)
		}
	}
	return t
}
