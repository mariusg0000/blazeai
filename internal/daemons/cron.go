// Cron schedule parsing and matching for daemon definitions.
//
// WHAT:  Parses the five-field cron subset used in daemon frontmatter and
//
//	decides whether a timestamp matches it.
//
// HOW:  Each field is expanded to a set of allowed values at parse time;
//
//	Matches compares the timestamp's local wall-clock fields against
//	those sets, with day-of-month and day-of-week both restricting (AND).
package daemons

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule is a parsed five-field cron expression.
//
// WHAT:  Holds the raw expression and the expanded value set per field.
// HOW:  Fields are minute, hour, day-of-month, month, day-of-week; each
//
//	cronField marks the allowed values in its range.
type Schedule struct {
	Raw    string
	fields [5]cronField
}

type cronField struct {
	lo  int
	set []bool // index is value-lo
}

var cronBounds = [5][2]int{
	{0, 59}, // minute
	{0, 23}, // hour
	{1, 31}, // day of month
	{1, 12}, // month
	{0, 6},  // day of week (0 = Sunday)
}

// ParseSchedule parses a five-field cron expression.
//
// WHAT:  Expands every field to its allowed values.
// HOW:  Each field is a comma list of `*`, `n`, `a-b`, `*/k`, or `a-b/k`
//
//	elements. Names, aliases, out-of-range values, zero steps, and
//	reversed ranges are errors.
func ParseSchedule(expr string) (Schedule, error) {
	parts := strings.Fields(expr)
	if len(parts) != 5 {
		return Schedule{}, fmt.Errorf("schedule %q: want 5 fields, got %d", expr, len(parts))
	}
	s := Schedule{Raw: expr}
	for i, part := range parts {
		field, err := parseCronField(part, cronBounds[i][0], cronBounds[i][1])
		if err != nil {
			return Schedule{}, fmt.Errorf("schedule %q: field %d %q: %w", expr, i+1, part, err)
		}
		s.fields[i] = field
	}
	return s, nil
}

func parseCronField(text string, lo, hi int) (cronField, error) {
	field := cronField{lo: lo, set: make([]bool, hi-lo+1)}
	for _, element := range strings.Split(text, ",") {
		if err := field.add(element, hi); err != nil {
			return cronField{}, err
		}
	}
	return field, nil
}

func (f *cronField) add(element string, hi int) error {
	if element == "" {
		return fmt.Errorf("empty element")
	}
	base, stepText, hasStep := strings.Cut(element, "/")
	if hasStep && strings.Contains(stepText, "/") {
		return fmt.Errorf("invalid element %q", element)
	}
	step := 1
	if hasStep {
		n, err := parseCronNumber(stepText)
		if err != nil {
			return fmt.Errorf("invalid step in %q", element)
		}
		if n == 0 {
			return fmt.Errorf("zero step in %q", element)
		}
		step = n
	}

	rangeLo, rangeHi := f.lo, hi
	switch {
	case base == "*":
		// Full range.
	case strings.Contains(base, "-"):
		loText, hiText, cut := strings.Cut(base, "-")
		if !cut || strings.Contains(hiText, "-") {
			return fmt.Errorf("invalid range %q", element)
		}
		var err error
		if rangeLo, err = parseCronNumber(loText); err != nil {
			return fmt.Errorf("invalid range %q", element)
		}
		if rangeHi, err = parseCronNumber(hiText); err != nil {
			return fmt.Errorf("invalid range %q", element)
		}
		if rangeLo > rangeHi {
			return fmt.Errorf("reversed range %q", element)
		}
	default:
		if hasStep {
			return fmt.Errorf("step requires * or a range in %q", element)
		}
		n, err := parseCronNumber(base)
		if err != nil {
			return fmt.Errorf("invalid value %q", element)
		}
		rangeLo, rangeHi = n, n
	}

	if rangeLo < f.lo || rangeHi > hi {
		return fmt.Errorf("value out of range %d-%d in %q", f.lo, hi, element)
	}
	for v := rangeLo; v <= rangeHi; v += step {
		f.set[v-f.lo] = true
	}
	return nil
}

func parseCronNumber(text string) (int, error) {
	if text == "" {
		return 0, fmt.Errorf("empty number")
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("not a number %q", text)
		}
	}
	return strconv.Atoi(text)
}

// String returns the raw cron expression.
func (s Schedule) String() string { return s.Raw }

// Matches reports whether t matches the schedule in local time.
//
// WHAT:  Compares t's local minute, hour, day-of-month, month, and
//
//	day-of-week against the parsed sets.
//
// HOW:  Day-of-month and day-of-week both restrict (AND): every field
//
//	must match. A zero Schedule matches nothing.
func (s Schedule) Matches(t time.Time) bool {
	local := t.Local()
	values := [5]int{
		local.Minute(),
		local.Hour(),
		local.Day(),
		int(local.Month()),
		int(local.Weekday()),
	}
	for i, v := range values {
		f := s.fields[i]
		if v < f.lo || v-f.lo >= len(f.set) || !f.set[v-f.lo] {
			return false
		}
	}
	return true
}
