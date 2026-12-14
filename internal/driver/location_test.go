package driver

import "testing"

// TestParseLocation checks that a location reads back as written, and that
// what is not a place on Earth, NaN included, is refused.
func TestParseLocation(t *testing.T) {
	lat, lon, err := ParseLocation(" 35.6812, 139.7671 ")
	if err != nil || lat != 35.6812 || lon != 139.7671 {
		t.Fatalf("ParseLocation = %v, %v, %v", lat, lon, err)
	}
	for _, s := range []string{"", "35.6812", "91,0", "0,181", "Inf,0", "NaN,0", "0,NaN", "nan,nan"} {
		if lat, lon, err := ParseLocation(s); err == nil {
			t.Errorf("ParseLocation(%q) = %v, %v; want an error", s, lat, lon)
		}
	}
}
