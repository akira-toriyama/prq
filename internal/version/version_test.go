package version

import "testing"

// Whether a test binary carries VCS stamps depends on the toolchain, so this
// cannot assert the commit or the date.
func TestResolveDefaultsToDev(t *testing.T) {
	if got := Resolve().Version; got != "dev" {
		t.Errorf("Version = %q, want %q", got, "dev")
	}
}

func TestInfoString(t *testing.T) {
	cases := []struct {
		name string
		in   Info
		want string
	}{
		{"tag only", Info{Version: "dev"}, "dev"},
		{"short commit", Info{Version: "dev", Commit: "abc1234"}, "dev (abc1234)"},
		{"long commit truncated to 7", Info{Version: "v1.2.3", Commit: "0123456789abcdef"}, "v1.2.3 (0123456)"},
		{"commit and date", Info{Version: "dev", Commit: "abc1234", Date: "2026-07-10T00:00:00Z"}, "dev (abc1234, 2026-07-10T00:00:00Z)"},
		{"modified", Info{Version: "dev", Commit: "abc1234", Date: "2026-07-10T00:00:00Z", Modified: true}, "dev (abc1234, 2026-07-10T00:00:00Z, modified)"},
		{"modified without date", Info{Version: "dev", Commit: "0123456789ab", Modified: true}, "dev (0123456, modified)"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.in.String(); got != c.want {
				t.Errorf("String() = %q, want %q", got, c.want)
			}
		})
	}
}
