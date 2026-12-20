package devices

import "testing"

func TestNormalizeCode(t *testing.T) {
	for in, want := range map[string]string{
		"BCDF-GHJK":    "BCDF-GHJK",
		"BCDFGHJK":     "BCDF-GHJK",
		"bcdf-ghjk":    "BCDF-GHJK",
		"bcdfghjk":     "BCDF-GHJK",
		"  bcdf ghjk ": "BCDF-GHJK",
		"BCDF":         "BCDF",
		"":             "",
	} {
		if got := normalizeCode(in); got != want {
			t.Errorf("normalizeCode(%q) = %q, want %q", in, got, want)
		}
	}
}
