package autonomous

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseCronAccepts(t *testing.T) {
	for _, expr := range []string{
		"*/5 * * * *",
		"*/15 * * * *",
		"0 * * * *",
		"30 9 * * *",
		"0 9 * * 1-5",
		"0 9 * * MON-FRI",
		"0 9 * * sun",
		"0,30 9 * * *",
		"5 */2 * * *",
		"0 0 1 jan *",
	} {
		t.Run(expr, func(t *testing.T) {
			s, err := ParseCron(expr)
			require.NoError(t, err)
			assert.Equal(t, time.UTC, s.Location)
		})
	}
}

func TestParseCronRejectsFormat(t *testing.T) {
	_, err := ParseCron("")
	apiErr(t, err, http.StatusBadRequest, "InvalidAutonomousConfig")
	for _, expr := range []string{
		"* * * *",
		"0 9 * * * *",
		"0  9 * * *",      // single spaces only, as in Python
		"@hourly",         // no descriptors
		"0 9 * * 7",       // weekday 0-6
		"0-30/5 9 * * *",  // no stepped ranges
		"60 9 * * *",      // out of range
		"50-10 9 * * *",   // reversed range (accepted by the grammar)
		"0 0 30 2 *",      // never fires
		"0 9 ? * *",       // no "?"
		"0 9 * * mon,1-3", // lists of values only
		"0 9 * janfeb *",  // names must parse
		"0 9 * * */mon",   // names are not replaced after "/"
		"CRON_TZ=UTC 0 9 * * *",
	} {
		t.Run(expr, func(t *testing.T) {
			_, err := ParseCron(expr)
			apiErr(t, err, http.StatusBadRequest, "InvalidCronExpression")
		})
	}
}

func TestParseCronRejectsShortIntervals(t *testing.T) {
	for _, expr := range []string{
		"* * * * *",
		"*/4 * * * *",
		"0,30 * * * *",    // Python: any list with a wildcard hour
		"0-10 * * * *",    // Python: any range with a wildcard hour
		"*/1 0-23 * * *",  // slipped through Python's heuristics
		"0-4 1 * * *",     // ditto: five runs a minute apart
		"0,2 9 * * *",     // two minutes apart
		"0,59 0,23 * * *", // 23:59 then 00:00 the next day
		"*/3 9 * * *",     // Python only checked steps with a wildcard hour
	} {
		t.Run(expr, func(t *testing.T) {
			_, err := ParseCron(expr)
			apiErr(t, err, http.StatusBadRequest, "InvalidAutonomousInterval")
		})
	}
}

func TestReplaceNames(t *testing.T) {
	assert.Equal(t, "1-5", replaceNames("MON-fri", dowNames, 0))
	assert.Equal(t, "12", replaceNames("dec", monthNames, 1))
	assert.Equal(t, "*/mon", replaceNames("*/mon", dowNames, 0))
	assert.Equal(t, "1mon", replaceNames("1mon", dowNames, 0))
	assert.Equal(t, "mon1", replaceNames("mon1", dowNames, 0))
}

func TestMinGap(t *testing.T) {
	gap := func(expr string) time.Duration {
		s, err := parseSchedule(expr)
		require.NoError(t, err)
		return minGap(s)
	}
	assert.Equal(t, 5*time.Minute, gap("*/5 * * * *"))
	assert.Equal(t, 24*time.Hour, gap("0 9 * * *"))
	assert.Equal(t, time.Hour, gap("0 * * * *"))
	assert.Equal(t, 30*time.Minute, gap("0,30 9 * * *"))
	assert.Equal(t, time.Hour, gap("59 0,23 * * *"), "23:59 to 00:59 across midnight")
}
