package web

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/diag"
	"github.com/luckfu/gemini-hands/internal/runtime"
)

func TestStatusConfigStopAndCSRF(t *testing.T) {
	home := t.TempDir()
	wsMain := filepath.Join(home, "main")
	wsExtra := filepath.Join(home, "extra")
	t.Setenv("GEMINI_HANDS_HOME", filepath.Join(home, ".gemini-hands"))
	t.Setenv("GEMINI_SPACE_HOME", "")

	// Seed config.json with a custom ListenHost so we can verify it is preserved.
	if _, err := config.Write(config.Config{
		Connect:    "local",
		ListenHost: "127.0.0.1",
		ListenPort: 7676,
		HoldMs:     45000,
		Workspace:  wsMain,
		Language:   "zh",
	}); err != nil {
		t.Fatal(err)
	}

	rt := runtime.New(1000, wsMain)
	gate := NewGate("secret-pw", rt, false)
	var stopped atomic.Bool
	gate.ConfigureConsole(ConsoleOptions{
		Version:    "test-v1",
		Connect:    "local",
		ListenHost: "127.0.0.1",
		ListenPort: 7676,
		MCPURL:     "http://127.0.0.1:7676/mcp",
		Workspace:  wsMain,
		Language:   "zh",
		HoldMs:     45000,
		OAuthStats: func() OAuthStats {
			return OAuthStats{ClientCount: 2, LastIssuedAt: time.Now()}
		},
		RecentRequests: func(limit int) []RequestEntry {
			return []RequestEntry{{Time: time.Now(), Method: "POST", Path: "/mcp", Status: 200, DurMs: 12, Auth: "bearer"}}
		},
		RunDiag: func() diag.Report {
			return diag.Report{
				PublicURL:    "https://example.ts.net",
				Paths:        []diag.PathResult{{Name: "direct", OK: true, Status: 200, Duration: 20 * time.Millisecond}},
				BrowserProxy: "直连",
				Advice:       []string{"链路健康"},
				GeneratedAt:  time.Now(),
			}
		},
		OnStop: func() { stopped.Store(true) },
	})

	mux := http.NewServeMux()
	gate.Routes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	// Unauthenticated /web/status -> 303 to /web/login?next=%2Fweb%2Fstatus
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := noFollow.Get(ts.URL + "/web/status")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || !strings.Contains(resp.Header.Get("Location"), "next=%2Fweb%2Fstatus") {
		t.Fatalf("unauth /web/status -> %d loc=%q", resp.StatusCode, resp.Header.Get("Location"))
	}

	// Open-redirect guard on safeNext
	if got := safeNext("https://evil.example"); got != "/web" {
		t.Fatalf("safeNext failed to block external URL: %q", got)
	}
	if got := safeNext("//evil.example"); got != "/web" {
		t.Fatalf("safeNext failed to block scheme-relative URL: %q", got)
	}

	// Login with cookie jar
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	loginResp, err := client.PostForm(ts.URL+"/web/login", url.Values{
		"owner_token": {"secret-pw"},
		"next":        {"/web/status"},
	})
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(loginResp.Body)
	loginResp.Body.Close()
	body := string(bodyBytes)
	if loginResp.StatusCode != http.StatusOK || !strings.Contains(body, "运行状态与诊断") || !strings.Contains(body, "test-v1") {
		t.Fatalf("status page missing expected content: code=%d", loginResp.StatusCode)
	}

	// CSRF cross-origin POST must be rejected with 403
	csrfReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/web/config/save", strings.NewReader("connect=local"))
	csrfReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	csrfReq.Header.Set("Origin", "https://evil.example")
	csrfResp, err := client.Do(csrfReq)
	if err != nil {
		t.Fatal(err)
	}
	csrfResp.Body.Close()
	if csrfResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 on cross-origin POST, got %d", csrfResp.StatusCode)
	}

	// Invalid config/save must return 400 and not overwrite config.json
	badResp, err := client.PostForm(ts.URL+"/web/config/save", url.Values{
		"connect":    {"local"},
		"listenPort": {"99999"},
		"language":   {"zh"},
		"holdMs":     {"45000"},
		"workspace":  {wsMain},
	})
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid port, got %d", badResp.StatusCode)
	}

	// Valid config/save with newline-separated workspaces must preserve ListenHost
	okResp, err := client.PostForm(ts.URL+"/web/config/save", url.Values{
		"connect":    {"local"},
		"listenPort": {"7677"},
		"language":   {"zh"},
		"holdMs":     {"45000"},
		"workspace":  {wsMain},
		"workspaces": {wsExtra + "\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	okBody, _ := io.ReadAll(okResp.Body)
	okResp.Body.Close()
	if okResp.StatusCode != http.StatusOK || !strings.Contains(string(okBody), "已保存，重启服务后生效") {
		t.Fatalf("config save failed: code=%d", okResp.StatusCode)
	}
	loaded, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ListenPort != 7677 || loaded.ListenHost != "127.0.0.1" || len(loaded.Workspaces) != 1 {
		t.Fatalf("unexpected saved config: %+v", loaded)
	}

	// POST /web/stop invokes OnStop asynchronously
	stopResp, err := client.Post(ts.URL+"/web/stop", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatal(err)
	}
	stopResp.Body.Close()
	if stopResp.StatusCode != http.StatusOK {
		t.Fatalf("/web/stop status %d", stopResp.StatusCode)
	}
	time.Sleep(200 * time.Millisecond)
	if !stopped.Load() {
		t.Fatal("expected OnStop callback to be invoked")
	}
}

func TestWebRestartAndToolErrorsPanel(t *testing.T) {
	dir := t.TempDir()
	auditPath := filepath.Join(dir, "audit.jsonl")
	if err := os.WriteFile(auditPath, []byte(`{"ts":"2026-12-23T19:00:00+08:00","session":"s1","tool":"write_file","args":"{\"Path\":\"C:/bad\"}","output":"outside workspace","isError":true}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(1000, dir)
	gate := NewGate("secret-owner", rt, false)
	var restarted atomic.Bool
	gate.ConfigureConsole(ConsoleOptions{
		Version:   "0.1.13",
		Connect:   "tailscale",
		Workspace: dir,
		AuditPath: auditPath,
		OnRestart: func() { restarted.Store(true) },
	})
	mux := http.NewServeMux()
	gate.Routes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	resp, err := client.PostForm(ts.URL+"/web/login", url.Values{"owner_token": {"secret-owner"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	stResp, err := client.Get(ts.URL + "/web/status")
	if err != nil {
		t.Fatal(err)
	}
	stBody, _ := io.ReadAll(stResp.Body)
	stResp.Body.Close()
	if !strings.Contains(string(stBody), "outside workspace") || !strings.Contains(string(stBody), "连接与运行自检结论") {
		t.Fatalf("/web/status missing tool error or root-cause banner: %s", string(stBody))
	}

	rstResp, err := client.Post(ts.URL+"/web/restart", "application/x-www-form-urlencoded", nil)
	if err != nil {
		t.Fatal(err)
	}
	rstResp.Body.Close()
	if rstResp.StatusCode != http.StatusOK {
		t.Fatalf("/web/restart status %d", rstResp.StatusCode)
	}
	time.Sleep(200 * time.Millisecond)
	if !restarted.Load() {
		t.Fatal("expected OnRestart callback to be invoked")
	}
}
