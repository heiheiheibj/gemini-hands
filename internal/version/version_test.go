package version

import (
	"strings"
	"testing"
)

func TestDisplayIncludesVersionAndBuildTime(t *testing.T) {
	got := Display()
	if !strings.HasPrefix(got, Version+" (built ") || !strings.HasSuffix(got, ")") {
		t.Fatalf("unexpected Display(): %q", got)
	}
	if strings.Contains(got, "unknown") {
		t.Fatalf("expected resolved build time, got %q", got)
	}

	orig := BuildTime
	defer func() { BuildTime = orig }()
	BuildTime = "2026-12-23 01:00:00"
	if got := Display(); got != Version+" (built 2026-12-23 01:00:00)" {
		t.Fatalf("override Display() = %q", got)
	}
}
