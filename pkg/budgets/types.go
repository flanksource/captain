// Package budgets owns Captain's multidimensional budget rule catalog,
// attribution, and settled-spend queries.
package budgets

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flanksource/captain/pkg/api"
	"github.com/google/uuid"
	"github.com/timberio/go-datemath"
)

// RuleMatch selects requests by host dimensions and resolved model identity.
type RuleMatch struct {
	Dimensions map[string]string `json:"dimensions,omitempty"`
	Models     []string          `json:"models,omitempty"`
}

// Rule is a live database budget rule.
type Rule struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Match     RuleMatch `json:"match"`
	GroupBy   []string  `json:"groupBy"`
	Amount    float64   `json:"amount"`
	Window    string    `json:"window"`
	CreatedAt time.Time `json:"createdAt"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// RuleInput is the authored rule accepted by catalog writes.
type RuleInput struct {
	Name    string    `json:"name"`
	Match   RuleMatch `json:"match,omitempty"`
	GroupBy []string  `json:"groupBy,omitempty"`
	Amount  float64   `json:"amount"`
	Window  string    `json:"window"`
}

var (
	ErrNotFound  = errors.New("budget rule not found")
	ErrNameTaken = errors.New("budget rule name is already taken")
	ErrReadOnly  = errors.New("budget catalog is read-only")
	ErrInvalid   = errors.New("invalid budget rule")
)

func normalizeInput(input RuleInput) (RuleInput, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Window = strings.TrimSpace(input.Window)
	if input.Name == "" || input.Amount <= 0 || input.Window == "" {
		return RuleInput{}, fmt.Errorf("%w: name, positive amount, and window are required", ErrInvalid)
	}
	if _, err := WindowStart(input.Window, time.Now().UTC()); err != nil {
		return RuleInput{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	dimensions := make(map[string]string, len(input.Match.Dimensions))
	for key, pattern := range input.Match.Dimensions {
		key, pattern = strings.TrimSpace(key), strings.TrimSpace(pattern)
		if key == "" || pattern == "" {
			return RuleInput{}, fmt.Errorf("%w: dimension keys and patterns cannot be blank", ErrInvalid)
		}
		dimensions[key] = pattern
	}
	input.Match.Dimensions = dimensions
	input.Match.Models = cleanList(input.Match.Models)
	groupBy := make([]string, 0, len(input.GroupBy))
	for _, key := range input.GroupBy {
		key = strings.TrimSpace(key)
		if key == "" {
			return RuleInput{}, fmt.Errorf("%w: groupBy keys cannot be blank", ErrInvalid)
		}
		groupBy = append(groupBy, key)
	}
	input.GroupBy = groupBy
	seen := map[string]bool{}
	for _, key := range input.GroupBy {
		if seen[key] {
			return RuleInput{}, fmt.Errorf("%w: groupBy repeats %q", ErrInvalid, key)
		}
		seen[key] = true
	}
	return input, nil
}

func cleanList(values []string) []string {
	out := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			out = append(out, value)
		}
	}
	return out
}

// WindowStart is where a budget window that ends at now starts: raw is datemath relative to now,
// such as now/M or now-30d, evaluated in UTC with weeks from Monday. An absolute or future start is
// refused.
func WindowStart(raw string, now time.Time) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if !strings.HasPrefix(raw, "now") {
		return time.Time{}, fmt.Errorf("budget window %q must be relative to now", raw)
	}
	if _, err := datemath.Parse(raw); err != nil {
		return time.Time{}, fmt.Errorf("invalid budget window %q: %w", raw, err)
	}
	// datemath rounds a Sunday to the Friday before, not the Monday, so each "/w" is rounded here
	// and datemath evaluates the steps between them, which it does right.
	start := now.UTC()
	steps := strings.Split(strings.TrimPrefix(raw, "now"), "/w")
	for i, step := range steps {
		if step != "" {
			var err error
			if start, err = datemath.ParseAndEvaluate("now"+step, datemath.WithNow(start), datemath.WithLocation(time.UTC)); err != nil {
				return time.Time{}, fmt.Errorf("invalid budget window %q: %w", raw, err)
			}
		}
		if i < len(steps)-1 {
			start = weekStart(start)
		}
	}
	start = start.UTC()
	if start.After(now.UTC()) {
		return time.Time{}, fmt.Errorf("budget window %q starts after now", raw)
	}
	return start, nil
}

// weekStart is midnight on the Monday that begins t's week.
func weekStart(t time.Time) time.Time {
	sinceMonday := (int(t.Weekday()) + 6) % 7
	return time.Date(t.Year(), t.Month(), t.Day()-sinceMonday, 0, 0, 0, 0, t.Location())
}

func ruleMatches(rule Rule, dimensions map[string]string, model api.Model) bool {
	for key, pattern := range rule.Match.Dimensions {
		value, ok := dimensions[key]
		if !ok || !(api.MatchPatterns{pattern}).Matches(value) {
			return false
		}
	}
	return modelMatches(rule.Match.Models, model)
}

func modelMatches(patterns []string, model api.Model) bool {
	if len(patterns) == 0 {
		return true
	}
	positive, matched := false, false
	for _, expression := range patterns {
		for _, pattern := range strings.Split(expression, ",") {
			pattern = strings.TrimSpace(pattern)
			negative := strings.HasPrefix(pattern, "!")
			if negative {
				pattern = strings.TrimSpace(strings.TrimPrefix(pattern, "!"))
			} else {
				positive = true
			}
			if selectorMatches(pattern, model) {
				if negative {
					return false
				}
				matched = true
			}
		}
	}
	return matched || !positive
}

func selectorMatches(pattern string, model api.Model) bool {
	if api.ModelSelectorMatches(pattern, model) {
		return true
	}
	identity := api.RuntimeIdentityOf(model)
	items := []string{
		model.Name, model.ID, identity.Provider + "/" + identity.Model,
		string(identity.Mode) + ":" + identity.Model,
		string(identity.Mode) + ":" + identity.Provider + "/" + identity.Model,
	}
	for _, item := range items {
		if item != "" && (api.MatchPatterns{pattern}).Matches(item) {
			return true
		}
	}
	return false
}
