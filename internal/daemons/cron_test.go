package daemons

import (
	"testing"
	"time"
)

func at(year int, month time.Month, day, hour, min int) time.Time {
	return time.Date(year, month, day, hour, min, 0, 0, time.Local)
}

// 2026-01-05 is a Monday; 2026-01-04 is a Sunday; 2026-01-03 is a Saturday.
func TestScheduleMatches(t *testing.T) {
	tests := []struct {
		expr string
		when time.Time
		want bool
	}{
		{"* * * * *", at(2026, 1, 5, 0, 0), true},
		{"* * * * *", at(2026, 6, 15, 23, 59), true},

		// Steps.
		{"*/15 * * * *", at(2026, 1, 5, 10, 0), true},
		{"*/15 * * * *", at(2026, 1, 5, 10, 15), true},
		{"*/15 * * * *", at(2026, 1, 5, 10, 30), true},
		{"*/15 * * * *", at(2026, 1, 5, 10, 45), true},
		{"*/15 * * * *", at(2026, 1, 5, 10, 7), false},

		// Single values.
		{"30 9 * * *", at(2026, 1, 5, 9, 30), true},
		{"30 9 * * *", at(2026, 1, 5, 9, 31), false},
		{"30 9 * * *", at(2026, 1, 5, 10, 30), false},

		// Ranges.
		{"0 9-17 * * *", at(2026, 1, 5, 9, 0), true},
		{"0 9-17 * * *", at(2026, 1, 5, 17, 0), true},
		{"0 9-17 * * *", at(2026, 1, 5, 18, 0), false},
		{"0 9-17 * * *", at(2026, 1, 5, 8, 0), false},

		// Range with step.
		{"0-30/10 * * * *", at(2026, 1, 5, 10, 0), true},
		{"0-30/10 * * * *", at(2026, 1, 5, 10, 10), true},
		{"0-30/10 * * * *", at(2026, 1, 5, 10, 20), true},
		{"0-30/10 * * * *", at(2026, 1, 5, 10, 30), true},
		{"0-30/10 * * * *", at(2026, 1, 5, 10, 40), false},
		{"0-30/10 * * * *", at(2026, 1, 5, 10, 5), false},

		// Lists (mixed elements).
		{"0,15,30 9 * * *", at(2026, 1, 5, 9, 15), true},
		{"0,15,30 9 * * *", at(2026, 1, 5, 9, 45), false},
		{"5,10-12,50 * * * *", at(2026, 1, 5, 10, 11), true},
		{"5,10-12,50 * * * *", at(2026, 1, 5, 10, 13), false},
		{"5,10-12,50 * * * *", at(2026, 1, 5, 10, 50), true},

		// Weekday restriction (1-5 = Mon-Fri).
		{"30 9 * * 1-5", at(2026, 1, 5, 9, 30), true},  // Monday
		{"30 9 * * 1-5", at(2026, 1, 9, 9, 30), true},  // Friday
		{"30 9 * * 1-5", at(2026, 1, 4, 9, 30), false}, // Sunday
		{"30 9 * * 1-5", at(2026, 1, 3, 9, 30), false}, // Saturday

		// Sunday is 0.
		{"0 0 * * 0", at(2026, 1, 4, 0, 0), true},
		{"0 0 * * 0", at(2026, 1, 5, 0, 0), false},

		// Month restriction.
		{"0 12 * 6 *", at(2026, 6, 15, 12, 0), true},
		{"0 12 * 6 *", at(2026, 7, 15, 12, 0), false},
		{"0 12 * 1,6,12 *", at(2026, 12, 25, 12, 0), true},
		{"0 12 * 1,6,12 *", at(2026, 2, 25, 12, 0), false},

		// Day-of-month restriction.
		{"0 12 15 * *", at(2026, 1, 15, 12, 0), true},
		{"0 12 15 * *", at(2026, 1, 16, 12, 0), false},

		// dom AND dow both restrict.
		{"0 12 5 * 1", at(2026, 1, 5, 12, 0), true},  // 5th and a Monday
		{"0 12 5 * 1", at(2026, 2, 5, 12, 0), false}, // 5th but a Thursday
		{"0 12 6 * 1", at(2026, 1, 5, 12, 0), false}, // Monday but not the 6th
		{"0 12 6 * 1", at(2026, 4, 6, 12, 0), true},  // Monday the 6th (2026-04-06)

		// Steps on other fields.
		{"0 */6 * * *", at(2026, 1, 5, 6, 0), true},
		{"0 */6 * * *", at(2026, 1, 5, 7, 0), false},
		{"0 0 * */3 *", at(2026, 1, 5, 0, 0), true},
		{"0 0 * */3 *", at(2026, 2, 5, 0, 0), false},
	}

	for _, tc := range tests {
		sched, err := ParseSchedule(tc.expr)
		if err != nil {
			t.Fatalf("ParseSchedule(%q) error: %v", tc.expr, err)
		}
		if sched.Raw != tc.expr {
			t.Errorf("ParseSchedule(%q).Raw = %q", tc.expr, sched.Raw)
		}
		if got := sched.Matches(tc.when); got != tc.want {
			t.Errorf("ParseSchedule(%q).Matches(%v) = %v, want %v", tc.expr, tc.when, got, tc.want)
		}
	}
}

func TestScheduleMatchesLocalTime(t *testing.T) {
	// A timestamp in another zone is evaluated by its local wall clock.
	sched, err := ParseSchedule("30 9 * * *")
	if err != nil {
		t.Fatal(err)
	}
	loc := time.FixedZone("UTC+14", 14*3600)
	// 2026-01-04 19:30 at UTC+14 is 05:30 UTC — only equal if local == UTC+14.
	other := time.Date(2026, 1, 5, 9, 30, 0, 0, loc)
	// Local is whatever the test machine uses; assert against the local conversion.
	want := other.Local().Hour() == 9 && other.Local().Minute() == 30
	if got := sched.Matches(other); got != want {
		t.Errorf("Matches(%v) = %v, want %v (local wall clock %v)", other, got, want, other.Local())
	}
}

func TestParseScheduleInvalid(t *testing.T) {
	invalid := []string{
		"",               // empty
		"* * * *",        // too few fields
		"* * * * * *",    // too many fields
		"@daily",         // alias
		"@every 5m",      // alias
		"JAN * * * *",    // month name in minute field
		"* * * JAN *",    // month name
		"* * * * MON",    // weekday name
		"60 * * * *",     // minute out of range
		"* 24 * * *",     // hour out of range
		"* * 0 * *",      // dom below range
		"* * 32 * *",     // dom above range
		"* * * 0 *",      // month below range
		"* * * 13 *",     // month above range
		"* * * * 7",      // dow above range (0-6 only)
		"*/0 * * * *",    // zero step
		"0-30/0 * * * *", // zero step on range
		"30-10 * * * *",  // reversed range
		"* * * * 5-1",    // reversed dow range
		"*-5 * * * *",    // malformed range
		"5- * * * *",     // malformed range
		"5/2 * * * *",    // step on a single value is not in the subset
		"*/ * * * *",     // empty step
		"1,,2 * * * *",   // empty list element
		", * * * *",      // empty element
		"1-2-3 * * * *",  // double range
		"1/2/3 * * * *",  // double step
		"-5 * * * *",     // negative
		"5.5 * * * *",    // non-integer
		"* * * * 1-8",    // range end out of range
		"0-60 * * * *",   // range end out of range
		"55-70 * * * *",  // range straddling the bound
	}
	for _, expr := range invalid {
		if _, err := ParseSchedule(expr); err == nil {
			t.Errorf("ParseSchedule(%q) = nil error, want error", expr)
		}
	}
}

func TestZeroScheduleMatchesNothing(t *testing.T) {
	var zero Schedule
	if zero.Matches(at(2026, 1, 5, 9, 30)) {
		t.Error("zero Schedule matched a time")
	}
}
