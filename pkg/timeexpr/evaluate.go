// Package timeexpr evaluates datemath expressions such as now/M, now-30d or 2024-01-07||/w in UTC,
// with weeks rounded to the Monday that begins them.
package timeexpr

import (
	"strings"
	"time"

	"github.com/timberio/go-datemath"
)

// Evaluate is the time expr names at now. go-datemath rounds a Sunday to the Friday before rather
// than the Monday, so Evaluate rounds each "/w" itself and lets datemath evaluate the steps between
// them: the anchor (now or an absolute date) with its first steps, then each later step from the
// time before it.
func Evaluate(expr string, now time.Time) (time.Time, error) {
	if _, err := datemath.Parse(expr); err != nil {
		return time.Time{}, err
	}
	steps := strings.Split(expr, "/w")
	t, err := datemath.ParseAndEvaluate(steps[0], datemath.WithNow(now), datemath.WithLocation(time.UTC))
	if err != nil {
		return time.Time{}, err
	}
	for _, step := range steps[1:] {
		t = weekStart(t)
		if step == "" {
			continue
		}
		if t, err = datemath.ParseAndEvaluate("now"+step, datemath.WithNow(t), datemath.WithLocation(time.UTC)); err != nil {
			return time.Time{}, err
		}
	}
	return t, nil
}

// weekStart is midnight on the Monday that begins t's week.
func weekStart(t time.Time) time.Time {
	sinceMonday := (int(t.Weekday()) + 6) % 7
	return time.Date(t.Year(), t.Month(), t.Day()-sinceMonday, 0, 0, 0, 0, t.Location())
}
