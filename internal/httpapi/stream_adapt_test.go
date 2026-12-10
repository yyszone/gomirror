package httpapi

import "testing"

func TestAutoProfileDownshiftAndRecovery(t *testing.T) {
	cases := []struct{ current, down, up string }{
		{"quality", "balanced", ""},
		{"balanced", "smooth", "quality"},
		{"smooth", "low", "balanced"},
		{"low", "", "smooth"},
	}
	for _, tc := range cases {
		if got := lowerAutoProfile(tc.current); got != tc.down {
			t.Errorf("lowerAutoProfile(%s)=%s want %s", tc.current, got, tc.down)
		}
		if got := raiseAutoProfile(tc.current); got != tc.up {
			t.Errorf("raiseAutoProfile(%s)=%s want %s", tc.current, got, tc.up)
		}
	}
}
