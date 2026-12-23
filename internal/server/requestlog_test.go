package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRequestRingCapacityAndSkipStatus(t *testing.T) {
	ring := NewRequestRing(200)
	for i := 0; i < 250; i++ {
		ring.Append(RequestEntry{
			Time:   time.Now(),
			Method: "POST",
			Path:   "/mcp",
			Status: 200,
			DurMs:  int64(i),
			Auth:   "bearer",
		})
	}
	all := ring.Recent(300)
	if len(all) != 200 {
		t.Fatalf("ring length = %d, want 200", len(all))
	}
	if all[0].DurMs != 249 {
		t.Fatalf("newest entry DurMs = %d, want 249", all[0].DurMs)
	}

	// Middleware should record in local mode (writeFile=false) and skip GET /web/status.
	ring2 := NewRequestRing(10)
	h := withRequestLog(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}), ring2, false)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/web/status", nil))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))

	got := ring2.Recent(10)
	if len(got) != 1 || got[0].Path != "/healthz" {
		t.Fatalf("expected only /healthz recorded, got %+v", got)
	}
}

func TestRequestLogRotationAndDatedFormat(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "requests.log")

	// Pre-populate > 100 bytes to trigger rotation with maxBytes=100.
	if err := os.WriteFile(logPath, []byte(strings.Repeat("x", 120)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	line := "[HTTP] 2026-12-23 00:45:08.053 POST /mcp -> 200 (5ms) auth=bearer"
	appendRequestLog(logPath, line, 100)

	rotated, err := os.ReadFile(logPath + ".1")
	if err != nil {
		t.Fatalf("expected rotated .1 file: %v", err)
	}
	if len(rotated) < 120 {
		t.Fatalf("rotated file too small: %d", len(rotated))
	}
	current, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(current), "2026-12-23 00:45:08.053") {
		t.Fatalf("current log missing dated line: %q", string(current))
	}
}

func TestSummarizeErrorBody(t *testing.T) {
	if got := summarizeErrorBody(`{"error":"invalid_token"}`); got != `"error":"invalid_token"}` {
		t.Fatalf("json error = %q", got)
	}
	if got := summarizeErrorBody("session not found\n"); got != "session not found" {
		t.Fatalf("plain text = %q", got)
	}
	if got := summarizeErrorBody("<!DOCTYPE html><html><body>404</body></html>"); got != "" {
		t.Fatalf("expected empty for html, got %q", got)
	}
	long := strings.Repeat("a", 120)
	if got := summarizeErrorBody(long); len(got) != 80 {
		t.Fatalf("expected truncated length 80, got %d", len(got))
	}
}
