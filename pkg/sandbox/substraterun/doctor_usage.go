package substraterun

import (
	"context"
	"fmt"
	"time"
)

type Limit struct {
	Window string     `json:"window"`
	Used   float64    `json:"usedPercent"`
	Reset  *time.Time `json:"resetsAt,omitempty"`
}

func (l Limit) check(provider string) Check {
	row := Check{Check: provider + " · " + l.Window, Status: "ok", Limit: &l,
		Detail: fmt.Sprintf("%g%% used", l.Used)}
	if l.Used >= 100 {
		row.Status = "warning"
	}
	if l.Reset != nil {
		row.Detail += " · resets " + l.Reset.UTC().Format("2006-01-02 15:04 UTC")
	}
	return row
}

type codexWindow struct {
	Used    *float64 `json:"used_percent"`
	Seconds int64    `json:"limit_window_seconds"`
	Reset   int64    `json:"reset_at"`
}

func (p modelProbe) codexUsage(ctx context.Context) []Check {
	var usage struct {
		Plan string `json:"plan_type"`
		Rate struct {
			Primary   codexWindow `json:"primary_window"`
			Secondary codexWindow `json:"secondary_window"`
		} `json:"rate_limit"`
	}
	if err := p.get(ctx, "https://chatgpt.com/backend-api/wham/usage", &usage); err != nil {
		return []Check{{Check: "Codex usage", Status: "unavailable", Detail: err.Error()}}
	}
	var rows []Check
	if modelLabel.MatchString(usage.Plan) {
		rows = append(rows, Check{Check: "Codex plan", Status: "ok", Detail: usage.Plan})
	}
	start := len(rows)
	for _, w := range []codexWindow{usage.Rate.Primary, usage.Rate.Secondary} {
		if w.Used == nil || w.Seconds <= 0 {
			continue
		}
		l := Limit{Used: *w.Used, Window: (time.Duration(w.Seconds) * time.Second).String()}
		if w.Seconds%86400 == 0 {
			l.Window = fmt.Sprintf("%dd", w.Seconds/86400)
		} else if w.Seconds%3600 == 0 {
			l.Window = fmt.Sprintf("%dh", w.Seconds/3600)
		}
		if w.Reset > 0 {
			reset := time.Unix(w.Reset, 0).UTC()
			l.Reset = &reset
		}
		rows = append(rows, l.check("Codex"))
	}
	if len(rows) == start {
		rows = append(rows, Check{Check: "Codex usage", Status: "unavailable", Detail: "No usage windows reported"})
	}
	return rows
}

func (p modelProbe) claudeUsage(ctx context.Context) []Check {
	type window struct {
		Used  *float64   `json:"utilization"`
		Reset *time.Time `json:"resets_at"`
	}
	var usage struct {
		Short  window `json:"five_hour"`
		Weekly window `json:"seven_day"`
		Sonnet window `json:"seven_day_sonnet"`
		Opus   window `json:"seven_day_opus"`
	}
	if err := p.get(ctx, "https://api.anthropic.com/api/oauth/usage", &usage); err != nil {
		return []Check{{Check: "Claude usage", Status: "unavailable", Detail: err.Error()}}
	}
	var rows []Check
	for _, w := range []struct {
		label string
		window
	}{
		{"5h", usage.Short}, {"7d", usage.Weekly}, {"7d Sonnet", usage.Sonnet}, {"7d Opus", usage.Opus},
	} {
		if w.Used != nil {
			rows = append(rows, Limit{Window: w.label, Used: *w.Used, Reset: w.Reset}.check("Claude"))
		}
	}
	if len(rows) == 0 {
		return []Check{{Check: "Claude usage", Status: "unavailable", Detail: "No usage windows reported"}}
	}
	return rows
}
