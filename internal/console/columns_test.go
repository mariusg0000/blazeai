// columns_test.go — tests for the reusable columnar list renderer.
// Covers empty input, column-major order, use of the whole width, narrow widths,
// per-column padding, offset effects, and ANSI-aware width measurement.
// Layer: console transport tests. Dependencies: console package.
package console

import "testing"

// TestFormatColumns verifies formatColumns layout rules.
func TestFormatColumns(t *testing.T) {
	for _, tc := range []struct {
		name   string
		items  []string
		width  int
		offset int
		want   string
	}{
		{"empty nil", nil, 80, 0, ""},
		{"empty slice", []string{}, 80, 0, ""},
		{"single item offset", []string{"item"}, 80, 2, "  item\n"},
		{"single item negative offset", []string{"item"}, 80, -5, "item\n"},
		{
			"column-major order",
			[]string{"a1", "b2", "c3", "d4", "e5", "f6"}, 11, 0,
			"a1  c3  e5\nb2  d4  f6\n",
		},
		{
			"one row when everything fits",
			[]string{"a", "b", "c", "d", "e", "f", "g", "h"}, 22, 0,
			"a  b  c  d  e  f  g  h\n",
		},
		{
			"two rows one column short of the full row",
			[]string{"a", "b", "c", "d", "e", "f", "g", "h"}, 21, 0,
			"a  c  e  g\nb  d  f  h\n",
		},
		{
			"narrow width one column",
			[]string{"longitem", "also"}, 5, 0,
			"longitem\nalso\n",
		},
		{
			"long item widens only its own column",
			[]string{"a", "bbb", "one-very-long-name", "c", "d", "e"}, 26, 0,
			"a    one-very-long-name  d\nbbb  c                   e\n",
		},
		{
			"offset reduces columns and prefixes rows",
			[]string{"a1", "b2", "c3", "d4", "e5", "f6"}, 11, 10,
			"          a1\n          b2\n          c3\n          d4\n          e5\n          f6\n",
		},
		{
			"ANSI item measured by visible width for column count",
			[]string{"\x1b[1;31mab\x1b[0m", "cd", "ef", "gh"}, 11, 0,
			"\x1b[1;31mab\x1b[0m  ef\ncd  gh\n",
		},
		{
			"ANSI item padded by visible width",
			[]string{"\x1b[1;31mab\x1b[0m", "long", "x", "y"}, 8, 0,
			"\x1b[1;31mab\x1b[0m    x\nlong  y\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatColumns(tc.items, tc.offset, tc.width); got != tc.want {
				t.Errorf("formatColumns(%q, %d, %d) = %q, want %q", tc.items, tc.offset, tc.width, got, tc.want)
			}
		})
	}
}
