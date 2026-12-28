package version

import (
	"runtime/debug"
	"testing"
)

// Whether a test binary carries VCS stamps depends on the toolchain, so this
// cannot assert the commit or the date.
func TestResolveDefaultsToDev(t *testing.T) {
	if got := Resolve().Version; got != "dev" {
		t.Errorf("Version = %q, want %q", got, "dev")
	}
}

// The build infos have the shapes that go1.27.5 embeds, as `go version -m` prints
// them.
func TestResolveFromBuildInfo(t *testing.T) {
	const (
		commit = "65fca83d2259f9afa6eadceda66bb54438a2bea5"
		date   = "2026-12-28T14:05:50Z"
		pseudo = "v1.0.1-0.20261228140550-65fca83d2259"
	)
	stamps := func(modified string) []debug.BuildSetting {
		return []debug.BuildSetting{
			{Key: "vcs", Value: "git"},
			{Key: "vcs.revision", Value: commit},
			{Key: "vcs.time", Value: date},
			{Key: "vcs.modified", Value: modified},
		}
	}
	source := Info{Version: "dev"}
	released := Info{Version: "1.2.3", Commit: "deadbeef", Date: "2030-12-31T00:00:00Z"}
	nix := Info{Version: "dev", Commit: "65fca83"}
	cases := []struct {
		name     string
		in       Info
		main     string
		settings []debug.BuildSetting
		want     Info
	}{
		{"go install of a tag", source, "v1.2.3", nil, Info{Version: "v1.2.3"}},
		{"go install of an untagged commit", source, pseudo, nil, Info{Version: pseudo}},
		{"checkout", source, pseudo, stamps("false"), Info{Version: "dev", Commit: commit, Date: date}},
		{"modified checkout", source, pseudo + "+dirty", stamps("true"), Info{Version: "dev", Commit: commit, Date: date, Modified: true}},
		{"directory without VCS stamps", source, "(devel)", nil, source},
		{"no module version", source, "", nil, source},
		{"nix build, which sets the commit alone", nix, "(devel)", nil, nix},
		{"linker values win", released, "v1.0.0", stamps("true"), released},
		{"linker values win without VCS stamps", released, "v1.0.0", nil, released},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bi := &debug.BuildInfo{Main: debug.Module{Version: c.main}, Settings: c.settings}
			if got := resolve(c.in, bi); got != c.want {
				t.Errorf("resolve() = %+v, want %+v", got, c.want)
			}
		})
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
