// Tests reading a session query's time: RFC 3339, or datemath relative to now or to a date, with
// weeks starting on Monday whatever day it is.
package cli

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseSessionQueryTimeStartsWeeksOnMonday(t *testing.T) {
	sunday := time.Date(2024, 1, 7, 23, 59, 0, 0, time.UTC)
	monday := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, value := range []string{"now/w", "2024-01-07||/w"} {
		got, err := parseSessionQueryTime(sessionQueryTimeOptions{Name: "from", Value: value, Now: sunday})
		require.NoError(t, err, value)
		assert.Equal(t, monday, got, value)
	}
}

func TestParseSessionQueryTimeSaysWhichTimeIsWrong(t *testing.T) {
	_, err := parseSessionQueryTime(sessionQueryTimeOptions{Name: "from", Value: "yesterday", Now: time.Now()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `invalid from timestamp "yesterday"`)
}
