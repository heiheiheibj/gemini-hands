package serverlog

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteRotationAndReadTail(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "server.log")

	writeTo(logPath, 1024, "info", "started version=0.1.13")
	writeTo(logPath, 1024, "warn", "funnel dropped")
	writeTo(logPath, 1024, "error", "exit status=1")

	lines := readTailFrom(logPath, 2)
	if len(lines) != 2 {
		t.Fatalf("expected 2 lines, got %d: %#v", len(lines), lines)
	}
	if !strings.Contains(lines[0], "[WARN]") || !strings.Contains(lines[1], "[ERROR]") {
		t.Fatalf("unexpected tail lines: %#v", lines)
	}

	// Trigger rotation with small maxBytes.
	writeTo(logPath, 10, "info", "after rotation")
	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated .1 file: %v", err)
	}
	after := readTailFrom(logPath, 5)
	if len(after) != 1 || !strings.Contains(after[0], "after rotation") {
		t.Fatalf("unexpected lines after rotation: %#v", after)
	}
}
