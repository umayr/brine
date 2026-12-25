package httpx

import "testing"

func TestNetwork(t *testing.T) {
	for ip, want := range map[string]string{
		"192.0.2.7":              "192.0.2.7",
		"::ffff:192.0.2.7":       "192.0.2.7",
		"::ffff:c000:207":        "192.0.2.7",
		"2001:db8:1:2::7":        "2001:db8:1:2::/64",
		"2001:db8:1:2:ff:ff:f:f": "2001:db8:1:2::/64",
		"2001:db8:1:3::7":        "2001:db8:1:3::/64",
		"fe80::1%eth0":           "fe80::/64",
		"::1":                    "::/64",
		"@":                      "@",
		"":                       "",
	} {
		if got := Network(ip); got != want {
			t.Errorf("Network(%q) = %q, want %q", ip, got, want)
		}
	}
}
