package diag

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestClassifyRootCausePriority(t *testing.T) {
	c := ClassifyRootCause(RootCauseInput{ServerRunning: false})
	if c.Level != "error" || !strings.Contains(c.Title, "未运行") {
		t.Fatalf("unexpected stopped cause: %+v", c)
	}
	c = ClassifyRootCause(RootCauseInput{ServerRunning: true, Connect: "tailscale", FunnelOK: false})
	if c.Level != "error" || !strings.Contains(c.Title, "Funnel") {
		t.Fatalf("unexpected funnel cause: %+v", c)
	}
	c = ClassifyRootCause(RootCauseInput{ServerRunning: true, Connect: "tailscale", FunnelOK: true, RecentAuth4xx: 4})
	if c.Level != "warn" || !strings.Contains(c.Title, "401/404") {
		t.Fatalf("unexpected auth4xx cause: %+v", c)
	}
	c = ClassifyRootCause(RootCauseInput{ServerRunning: true, Connect: "tailscale", FunnelOK: true, RecentToolErrs: 2, LastToolErr: "outside workspace"})
	if c.Level != "warn" || !strings.Contains(c.Summary, "outside workspace") {
		t.Fatalf("unexpected tool err cause: %+v", c)
	}
	c = ClassifyRootCause(RootCauseInput{ServerRunning: true, Connect: "tailscale", FunnelOK: true})
	if c.Level != "ok" {
		t.Fatalf("expected ok cause: %+v", c)
	}
}

func TestReadRecentToolErrors(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	now := time.Now()
	old := now.Add(-2 * time.Hour).Format(time.RFC3339)
	recent := now.Add(-2 * time.Minute).Format(time.RFC3339)
	content := strings.Join([]string{
		`{"ts":"` + old + `","session":"s1","tool":"read_file","args":"{}","output":"ok","isError":false}`,
		`{"ts":"` + old + `","session":"s1","tool":"write_file","args":"{\"Path\":\"C:/x\"}","output":"outside workspace","isError":true}`,
		`{"ts":"` + recent + `","session":"s2","tool":"run_command","args":"{\"CommandLine\":\"del /f a\"}","output":"Refused a destructive command","isError":true}`,
	}, "\n") + "\n"
	if err := os.WriteFile(auditPath, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	all := ReadRecentToolErrors(auditPath, 10, 0)
	if len(all) != 2 {
		t.Fatalf("expected 2 errors, got %d", len(all))
	}
	if all[0].Tool != "run_command" || all[1].Tool != "write_file" {
		t.Fatalf("expected newest first, got %+v", all)
	}

	onlyRecent := ReadRecentToolErrors(auditPath, 10, 10*time.Minute)
	if len(onlyRecent) != 1 || onlyRecent[0].Tool != "run_command" {
		t.Fatalf("expected 1 recent error, got %+v", onlyRecent)
	}
}
