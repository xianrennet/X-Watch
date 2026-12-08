package common

import "testing"

func TestNormalizeIPVersion(t *testing.T) {
	cases := map[string]string{
		"":       IPVersionAuto,
		"auto":   IPVersionAuto,
		"4":      IPVersionIPv4,
		"v4":     IPVersionIPv4,
		"IPv4":   IPVersionIPv4,
		"6":      IPVersionIPv6,
		"v6":     IPVersionIPv6,
		" IPV6 ": IPVersionIPv6,
		"tcp6":   IPVersionAuto,
	}
	for in, want := range cases {
		if got := NormalizeIPVersion(in); got != want {
			t.Errorf("NormalizeIPVersion(%q)=%q want %q", in, got, want)
		}
	}
}
