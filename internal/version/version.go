// Package version holds the gemini-hands binary version and build timestamp.
// Release builds can override Version and BuildTime with -ldflags -X.
package version

import (
	"os"
	"runtime/debug"
	"strings"
	"time"
)

// Version is the binary version. CI sets it from the git ref.
var Version = "0.1.13"

// BuildTime is the build timestamp. Can be set via -ldflags "-X .../internal/version.BuildTime=...".
// When unset, ResolvedBuildTime falls back to the executable's modification time or VCS commit time.
var BuildTime = ""

// ResolvedBuildTime returns the explicit BuildTime when set, otherwise the
// executable's local modification time (accurate for local `go build`), or
// finally the embedded VCS timestamp.
func ResolvedBuildTime() string {
	if t := strings.TrimSpace(BuildTime); t != "" {
		return t
	}
	if exe, err := os.Executable(); err == nil {
		if info, err := os.Stat(exe); err == nil {
			return info.ModTime().Local().Format("2006-01-02 15:04:05")
		}
	}
	if bi, ok := debug.ReadBuildInfo(); ok {
		for _, s := range bi.Settings {
			if s.Key == "vcs.time" && s.Value != "" {
				if parsed, err := time.Parse(time.RFC3339, s.Value); err == nil {
					return parsed.Local().Format("2006-01-02 15:04:05")
				}
				return s.Value
			}
		}
	}
	return "unknown"
}

// Display returns "Version (built YYYY-MM-DD HH:MM:SS)".
func Display() string {
	return Version + " (built " + ResolvedBuildTime() + ")"
}
