// Package version isolates build identity, overridden at release time via
// -ldflags "-X github.com/akira-toriyama/prq/internal/version.<Field>=...".
// Defaults describe a from-source build: Version "dev", with Commit/Date left
// for the runtime/debug VCS stamp to fill in — an un-stamped `go build` binary
// is still identifiable.
package version

import "runtime/debug"

// Set only by the linker. A value written here would go stale.
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
)

type Info struct {
	Version  string `json:"version"`
	Commit   string `json:"commit"`
	Date     string `json:"date"`
	Modified bool   `json:"modified"`
}

func Resolve() Info {
	info := Info{Version: Version, Commit: Commit, Date: Date}
	if info.Commit != "" && info.Date != "" {
		return info
	}
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return info
	}
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			if info.Commit == "" {
				info.Commit = s.Value
			}
		case "vcs.time":
			if info.Date == "" {
				info.Date = s.Value
			}
		case "vcs.modified":
			if s.Value == "true" {
				info.Modified = true
			}
		}
	}
	return info
}

func (i Info) String() string {
	s := i.Version
	if i.Commit == "" {
		return s
	}
	short := i.Commit
	if len(short) > 7 {
		short = short[:7]
	}
	s += " (" + short
	if i.Date != "" {
		s += ", " + i.Date
	}
	if i.Modified {
		s += ", modified"
	}
	return s + ")"
}
