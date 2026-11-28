package youtube

import "testing"

func TestParseISODuration(t *testing.T) {
	cases := map[string]int{
		"PT10M12S": 612,
		"PT1H":     3600,
		"PT45S":    45,
		"P1DT2H":   93600,
		"bad":      0,
	}
	for in, want := range cases {
		if got := parseISODuration(in); got != want {
			t.Errorf("parseISODuration(%q) = %d, want %d", in, got, want)
		}
	}
}
