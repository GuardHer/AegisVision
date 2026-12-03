package version

import (
	"fmt"
	"runtime"
	"strings"
)

// Build-time metadata injected via -ldflags:
//
//	-X aegisvision/backend/internal/version.Version=0.1.0
//	-X aegisvision/backend/internal/version.GitCommit=abc1234
//	-X aegisvision/backend/internal/version.BuildTime=2026-12-03T06:00:00Z
var (
	Version   = "0.1.0"
	GitCommit = "dev"
	BuildTime = "unknown"
)

// Info describes the running binary's version metadata.
type Info struct {
	Service   string `json:"service"`
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
	BuildTime string `json:"build_time"`
	GoVersion string `json:"go_version"`
}

// Current returns the normalized build metadata for the given service name.
func Current(service string) Info {
	v := strings.TrimSpace(Version)
	if v == "" {
		v = "0.0.0-dev"
	}
	c := strings.TrimSpace(GitCommit)
	if c == "" {
		c = "dev"
	}
	t := strings.TrimSpace(BuildTime)
	if t == "" {
		t = "unknown"
	}
	return Info{
		Service:   service,
		Version:   v,
		GitCommit: c,
		BuildTime: t,
		GoVersion: runtime.Version(),
	}
}

// String formats the build metadata into a single human-readable line.
func (i Info) String() string {
	return fmt.Sprintf("%s v%s (commit=%s, built=%s, %s)", i.Service, i.Version, i.GitCommit, i.BuildTime, i.GoVersion)
}
