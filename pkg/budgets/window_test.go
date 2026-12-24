// Tests where a budget window starts: relative datemath evaluated in UTC with weeks from Monday, and
// why an absolute, unparseable or future window is refused.
package budgets_test

import (
	"testing"
	"time"

	"github.com/flanksource/captain/pkg/budgets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWindowStart(t *testing.T) {
	now := time.Date(2026, 11, 11, 15, 30, 0, 0, time.UTC)

	for window, want := range map[string]time.Time{
		"now/d":   time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC),
		"now/M":   time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC),
		"now-30d": now.AddDate(0, 0, -30),
		" now/d ": time.Date(2026, 11, 11, 0, 0, 0, 0, time.UTC),
	} {
		start, err := budgets.WindowStart(window, now)
		require.NoError(t, err, window)
		assert.Equal(t, want, start, window)
	}

	for window, reason := range map[string]string{
		"2026-11-01": `budget window "2026-11-01" must be relative to now`,
		"now+1d":     `budget window "now+1d" starts after now`,
		"now-x":      `invalid budget window "now-x": `,
	} {
		_, err := budgets.WindowStart(window, now)
		require.Error(t, err, window)
		assert.Contains(t, err.Error(), reason, window)
	}
}

func TestWindowStartRoundsWeeksToMonday(t *testing.T) {
	monday := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for day := range 7 {
		now := monday.AddDate(0, 0, day).Add(23*time.Hour + 59*time.Minute)
		start, err := budgets.WindowStart("now/w", now)
		require.NoError(t, err)
		assert.Equal(t, monday, start, "this week, on %s", now.Weekday())
	}

	sunday := time.Date(2024, 1, 7, 23, 59, 0, 0, time.UTC)
	thursday := time.Date(2024, 1, 4, 23, 59, 0, 0, time.UTC)
	for _, test := range []struct {
		window string
		now    time.Time
		want   time.Time
	}{
		// 25 days before Thursday 4 January is Sunday 10 December, whose week began Monday 4 December.
		{"now-25d/w", thursday, time.Date(2023, 12, 4, 0, 0, 0, 0, time.UTC)},
		{"now/w-1d", sunday, time.Date(2023, 12, 31, 0, 0, 0, 0, time.UTC)},
		{"now-1w/w", sunday, time.Date(2023, 12, 25, 0, 0, 0, 0, time.UTC)},
		{"now/w/d", sunday, monday},
	} {
		start, err := budgets.WindowStart(test.window, test.now)
		require.NoError(t, err, test.window)
		assert.Equal(t, test.want, start, test.window)
	}
}
