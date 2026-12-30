package clientkey

import "testing"

func TestOfPrefix(t *testing.T) {
	for _, c := range []struct {
		ip   string
		bits int
		want string
	}{
		{"2001:db8:0:ff12:3::1", 64, "2001:db8:0:ff12::/64"},
		{"2001:db8:0:ff12:3::1", 56, "2001:db8:0:ff00::/56"},
		{"2001:db8:0:ff12:3::1", 60, "2001:db8:0:ff10::/60"},
		{"2001:db8:0:ff12:3::1", 48, "2001:db8::/48"},
		{"fe80::1:2:3:4%eth0", 48, "fe80::/48"},
		{"192.0.2.7", 48, "192.0.2.7"},
		{"::ffff:192.0.2.7", 48, "::ffff:192.0.2.7"},
		{"@", 56, "@"}, {"", 56, ""},
		{"2001:db8::1", 129, "2001:db8::1"},
	} {
		if got := OfPrefix(c.ip, c.bits); got != c.want {
			t.Errorf("OfPrefix(%q, %d) = %q, want %q", c.ip, c.bits, got, c.want)
		}
	}
}

func TestOf(t *testing.T) {
	cases := map[string]string{
		"192.0.2.7":            "192.0.2.7",
		"::ffff:192.0.2.7":     "::ffff:192.0.2.7",
		"2001:db8:1:2:3:4:5:6": "2001:db8:1:2::/64",
		"2001:db8:1:2:ffff::1": "2001:db8:1:2::/64",
		"fe80::1%eth0":         "fe80::/64",
		"":                     "",
		"not an address":       "not an address",
	}
	for in, want := range cases {
		if got := Of(in); got != want {
			t.Errorf("Of(%q) = %q, want %q", in, got, want)
		}
	}
}
