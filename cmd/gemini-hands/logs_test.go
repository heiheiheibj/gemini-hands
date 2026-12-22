package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogsTailErrorsMissingAndRotation(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "requests.log")

	// Missing file -> friendly message, exit 0
	var out, errOut bytes.Buffer
	code := runLogsFile(context.Background(), logPath, 30, false, false, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "尚不存在") {
		t.Fatalf("missing file: code=%d out=%q err=%q", code, out.String(), errOut.String())
	}

	content := strings.Join([]string{
		"[HTTP] 2026-12-23 00:01:00.000 POST /mcp -> 200 (5ms) auth=bearer",
		"[HTTP] 2026-12-23 00:02:00.000 HEAD /mcp -> 401 (1ms) auth=none",
		"[HTTP] 2026-12-23 00:03:00.000 POST /mcp -> 500 (2ms) auth=bearer",
		"[HTTP] 2026-12-23 00:04:00.000 POST /mcp -> 200 (4ms) auth=bearer",
	}, "\n") + "\n"
	if err := os.WriteFile(logPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	// --tail 2
	out.Reset()
	code = runLogsFile(context.Background(), logPath, 2, false, false, &out, &errOut)
	if code != 0 || strings.Contains(out.String(), "00:01:00") || !strings.Contains(out.String(), "00:04:00") {
		t.Fatalf("tail 2 failed: code=%d out=%q", code, out.String())
	}

	// --errors
	out.Reset()
	code = runLogsFile(context.Background(), logPath, 30, true, false, &out, &errOut)
	if code != 0 || strings.Contains(out.String(), "-> 200") || !strings.Contains(out.String(), "-> 401") || !strings.Contains(out.String(), "-> 500") {
		t.Fatalf("errors filter failed: code=%d out=%q", code, out.String())
	}

	// pollLogChunk rotation reset (size < offset)
	if err := os.WriteFile(logPath, []byte("short-line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	chunk, nextOff, rotated, ok := pollLogChunk(logPath, 9999)
	if !ok || !rotated || chunk != "short-line\n" || nextOff != int64(len("short-line\n")) {
		t.Fatalf("rotation reset failed: ok=%v rotated=%v chunk=%q nextOff=%d", ok, rotated, chunk, nextOff)
	}
}
