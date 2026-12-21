package buildinfo

import "testing"

// TestShort verifies the display form of each kind of stamped version.
func TestShort(t *testing.T) {
	cases := map[string]string{
		"v1.2.3-":                 "v1.2.3",
		"v1.2.3-4-gabc":           "v1.2.3+",
		"v1.2.3":                  "v1.2.3",
		"v2.3.0":                  "v2.3.0",
		"v2.3.0-4-g1a2b3c4":       "v2.3.0+",
		"v2.3.0-4-g1a2b3c4-dirty": "v2.3.0+",
		"v2.3.0-dirty":            "v2.3.0+",
		"dev":                     "dev",
	}
	for in, want := range cases {
		if got := short(in); got != want {
			t.Errorf("short(%q) = %q, want %q", in, got, want)
		}
	}
}
