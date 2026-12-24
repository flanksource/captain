// Tests evaluating datemath expressions: relative to now or to an absolute date, in UTC, with weeks
// rounded to Monday on every day of the week.
package timeexpr_test

import (
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/timeexpr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEvaluateRoundsWeeksToMonday(t *testing.T) {
	monday := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for day := range 7 {
		now := monday.AddDate(0, 0, day).Add(23*time.Hour + 59*time.Minute)
		got, err := timeexpr.Evaluate("now/w", now)
		require.NoError(t, err)
		assert.Equal(t, monday, got, "this week, on %s", now.Weekday())
	}

	sunday := time.Date(2024, 1, 7, 23, 59, 0, 0, time.UTC)
	for expr, want := range map[string]time.Time{
		// 25 days before Sunday 7 January is Wednesday 13 December, whose week began Monday 11 December.
		"now-25d/w": time.Date(2023, 12, 11, 0, 0, 0, 0, time.UTC),
		"now/w-1d":  time.Date(2023, 12, 31, 0, 0, 0, 0, time.UTC),
		"now-1w/w":  time.Date(2023, 12, 25, 0, 0, 0, 0, time.UTC),
		"now/w/d":   monday,
		// From an absolute date: Sunday 7 January, and Saturday 6 January a day before it.
		"2024-01-07||/w":    monday,
		"2024-01-07||-1d/w": monday,
		"2024-01-07||+1d/w": time.Date(2024, 1, 8, 0, 0, 0, 0, time.UTC),
	} {
		got, err := timeexpr.Evaluate(expr, sunday)
		require.NoError(t, err, expr)
		assert.Equal(t, want, got, expr)
	}
}

func TestEvaluateLeavesOtherUnitsToDatemath(t *testing.T) {
	now := time.Date(2026, 11, 11, 15, 30, 0, 0, time.UTC)
	for expr, want := range map[string]time.Time{
		"now":          now,
		"now/M":        time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		"now-30d":      now.AddDate(0, 0, -30),
		"now-1M/M":     time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC),
		"2026-11-01":   time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		"2026-11-01||": time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
	} {
		got, err := timeexpr.Evaluate(expr, now)
		require.NoError(t, err, expr)
		assert.Equal(t, want, got, expr)
	}
}

// The callers name the expression in their own errors, so Evaluate returns datemath's alone.
func TestEvaluateRefusesWhatIsNotDatemath(t *testing.T) {
	for _, expr := range []string{"now-x", "now/w-x", "yesterday"} {
		_, err := timeexpr.Evaluate(expr, time.Now())
		assert.Error(t, err, expr)
	}
}
