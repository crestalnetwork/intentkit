package autonomous

import (
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/hack-fan/x/xerr"
	"github.com/robfig/cron/v3"
)

// MinInterval is the shortest allowed gap between two runs of a task.
const MinInterval = 5 * time.Minute

// cronParser reads the five standard fields (minute hour day-of-month month
// day-of-week); descriptors such as @hourly are not accepted.
var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// cronFields is the grammar the Python service accepted (the cron-validator
// package, UNIX flavor): per field a wildcard, a value, a range, a list of
// values, or a step over a wildcard or a value.
var cronFields = [5]*regexp.Regexp{
	field(`[0-5]?\d`, `[0-5]?[1-9]|[1-5]0`),
	field(`[01]?\d|2[0-3]`, `[01]?[1-9]|2[0-3]|10`),
	field(`[1-2]?[1-9]|[1-3]0|31`, `[1-2]?[1-9]|[1-3]0|31`),
	field(`[1-9]|1[0-2]`, `[1-9]|1[0-2]`),
	field(`[0-6]`, `[1-6]`),
}

func field(value, step string) *regexp.Regexp {
	v := "(?:" + value + ")"
	return regexp.MustCompile(`^(?:\*|` + v + `|` + v + `-` + v + `|` + v + `(?:,` + v + `)+|(?:\*|` + v + `)/(?:` + step + `))$`)
}

var (
	monthNames = []string{"jan", "feb", "mar", "apr", "may", "jun", "jul", "aug", "sep", "oct", "nov", "dec"}
	dowNames   = []string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}
)

func errCronFormat(expr string) error {
	return xerr.New(http.StatusBadRequest, "InvalidCronExpression", "Invalid cron expression format: "+expr)
}

var errInterval = xerr.New(http.StatusBadRequest, "InvalidAutonomousInterval",
	fmt.Sprintf("The shortest execution interval is %d minutes", int(MinInterval/time.Minute)))

// ParseCron validates a task schedule as the API accepts it and returns it
// (UTC). Errors are xerr values with the Python service's keys.
//
// On top of the Python rules it rejects schedules that never fire and any
// schedule whose actual gap between runs is below MinInterval (Python's
// heuristics let e.g. "*/1 0-23 * * *" through).
func ParseCron(expr string) (*cron.SpecSchedule, error) {
	if expr == "" {
		return nil, xerr.New(http.StatusBadRequest, "InvalidAutonomousConfig", "cron must have a value")
	}
	parts := strings.Split(expr, " ")
	if len(parts) != 5 {
		return nil, errCronFormat(expr)
	}
	named := []string{parts[0], parts[1], parts[2], replaceNames(parts[3], monthNames, 1), replaceNames(parts[4], dowNames, 0)}
	for i, p := range named {
		if !cronFields[i].MatchString(p) {
			return nil, errCronFormat(expr)
		}
	}

	// Python also refused any minute list or range under a wildcard hour,
	// whatever the gap ("0,30 * * * *"); minGap below covers its other
	// rules.
	if strings.ContainsAny(parts[0], ",-") && parts[1] == "*" {
		return nil, errInterval
	}

	s, err := parseSchedule(expr)
	if err != nil {
		return nil, errCronFormat(expr)
	}
	if s.Next(time.Now()).IsZero() {
		return nil, errCronFormat(expr)
	}
	if minGap(s) < MinInterval {
		return nil, errInterval
	}
	return s, nil
}

// parseSchedule parses a stored cron leniently (no interval policy), so
// tasks created under older rules keep running.
func parseSchedule(expr string) (*cron.SpecSchedule, error) {
	sched, err := cronParser.Parse(expr)
	if err != nil {
		return nil, err
	}
	s := sched.(*cron.SpecSchedule) // without descriptors, always a spec
	s.Location = time.UTC
	return s, nil
}

// minGap returns the shortest gap between two consecutive fire times. It
// looks at the minute and hour sets only and assumes consecutive days can
// both fire, so it errs on the strict side.
func minGap(s *cron.SpecSchedule) time.Duration {
	const day = 24 * 60
	first, prev, gap := -1, -1, day
	for h := range 24 {
		if s.Hour&(1<<uint(h)) == 0 {
			continue
		}
		for m := range 60 {
			if s.Minute&(1<<uint(m)) == 0 {
				continue
			}
			t := h*60 + m
			if first < 0 {
				first = t
			} else {
				gap = min(gap, t-prev)
			}
			prev = t
		}
	}
	if first >= 0 {
		gap = min(gap, first+day-prev)
	}
	return time.Duration(gap) * time.Minute
}

// replaceNames ports cron-validator's name substitution: a three-letter
// name (any case) not preceded by a digit or "/" and not followed by a
// digit becomes its number (index + offset).
func replaceNames(part string, names []string, offset int) string {
	var b strings.Builder
	for i := 0; i < len(part); {
		if i+3 <= len(part) && (i == 0 || !isDigitOrSlash(part[i-1])) && (i+3 == len(part) || !isDigit(part[i+3])) {
			if n := nameIndex(part[i:i+3], names); n >= 0 {
				b.WriteString(strconv.Itoa(n + offset))
				i += 3
				continue
			}
		}
		b.WriteByte(part[i])
		i++
	}
	return b.String()
}

func nameIndex(s string, names []string) int {
	for i, n := range names {
		if strings.EqualFold(s, n) {
			return i
		}
	}
	return -1
}

func isDigit(c byte) bool        { return c >= '0' && c <= '9' }
func isDigitOrSlash(c byte) bool { return isDigit(c) || c == '/' }
