package web

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	goruntime "runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/luckfu/gemini-hands/internal/i18n"
	"github.com/luckfu/gemini-hands/internal/runtime"
)

func TestLoginCookieAndThrottle(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	gate := NewGate("owner-password-ok", rt, true)
	mux := http.NewServeMux()
	gate.Routes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ok, err := client.Post(ts.URL+"/web/login", "application/x-www-form-urlencoded", strings.NewReader("owner_token=owner-password-ok"))
	if err != nil {
		t.Fatal(err)
	}
	defer ok.Body.Close()
	if ok.StatusCode != http.StatusSeeOther {
		t.Fatalf("login status %d", ok.StatusCode)
	}
	cookie := ok.Header.Get("Set-Cookie")
	if !strings.Contains(cookie, "Secure") || !strings.Contains(cookie, "HttpOnly") {
		t.Fatalf("cookie %s", cookie)
	}
	for i := 0; i < 10; i++ {
		bad, err := http.NewRequest(http.MethodPost, ts.URL+"/web/login", strings.NewReader("owner_token=wrong"))
		if err != nil {
			t.Fatal(err)
		}
		bad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		bad.Header.Set("CF-Connecting-IP", "203.0.113.10")
		resp, err := client.Do(bad)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d status %d", i, resp.StatusCode)
		}
	}
	throttled, err := http.NewRequest(http.MethodPost, ts.URL+"/web/login", strings.NewReader("owner_token=owner-password-ok"))
	if err != nil {
		t.Fatal(err)
	}
	throttled.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	throttled.Header.Set("CF-Connecting-IP", "203.0.113.10")
	resp, err := client.Do(throttled)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("throttle status %d", resp.StatusCode)
	}
	png, err := http.Get(ts.URL + "/icon.png")
	if err != nil {
		t.Fatal(err)
	}
	defer png.Body.Close()
	if png.StatusCode != 200 || !strings.Contains(png.Header.Get("Content-Type"), "image/png") {
		t.Fatalf("icon %d %s", png.StatusCode, png.Header.Get("Content-Type"))
	}
}

func TestPNGIs512(t *testing.T) {
	data := PNG()
	if len(data) < 24 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatal("not a png")
	}
	width := int(data[16])<<24 | int(data[17])<<16 | int(data[18])<<8 | int(data[19])
	height := int(data[20])<<24 | int(data[21])<<16 | int(data[22])<<8 | int(data[23])
	if width != 512 || height != 512 {
		t.Fatalf("size %dx%d", width, height)
	}
}

func TestWebConsoleLayoutAndControls(t *testing.T) {
	i18n.Set("zh")
	defer i18n.Set("en")

	rt := runtime.New(1000, t.TempDir())
	rt.SetSandbox(false)
	defer rt.KillAll()

	gate := NewGate("secret-pw", rt, false)
	mux := http.NewServeMux()
	gate.Routes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}

	loginResp, err := client.Post(ts.URL+"/web/login", "application/x-www-form-urlencoded", strings.NewReader("owner_token=secret-pw"))
	if err != nil {
		t.Fatal(err)
	}
	loginBody, _ := io.ReadAll(loginResp.Body)
	loginResp.Body.Close()
	if loginResp.StatusCode != http.StatusOK {
		t.Fatalf("login status %d: %s", loginResp.StatusCode, loginBody)
	}

	// Empty state should include CSS styles, idle text, and no-approvals notice.
	initial := string(loginBody)
	for _, want := range []string{
		"<style>body{font:14px sans-serif;margin:24px}",
		i18n.T("web.no_approvals", nil),
		i18n.T("web.idle", nil),
		i18n.T("web.title", nil),
	} {
		if !strings.Contains(initial, want) {
			t.Fatalf("initial /web missing %q in:\n%s", want, initial)
		}
	}

	// Request an approval and spawn a background command.
	item := rt.RequestApproval("session-abcdef123456", "rm -rf build", "destructive test")
	sess := rt.Session("session-abcdef123456")
	sleepCmd := "sleep 30"
	if goruntime.GOOS == "windows" {
		sleepCmd = "ping -n 30 127.0.0.1"
	}
	if _, runErr := runtime.RunCommand(rt, sess, sleepCmd, true, 500, false); runErr != nil {
		t.Fatal(runErr)
	}

	resp, err := client.Get(ts.URL + "/web")
	if err != nil {
		t.Fatal(err)
	}
	bodyBytes, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	body := string(bodyBytes)

	for _, want := range []string{
		"border:2px solid #c00;background:#fff0f0",
		"action='/web/approve'",
		"action='/web/deny'",
		i18n.T("web.approve", nil),
		i18n.T("web.deny", nil),
		"action='/web/kill'",
		sleepCmd,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/web missing %q in:\n%s", want, body)
		}
	}

	// Deny removes the pending approval and shows the denial notice.
	denyResp, err := client.Post(ts.URL+"/web/deny", "application/x-www-form-urlencoded", strings.NewReader("approval_id="+item.ID))
	if err != nil {
		t.Fatal(err)
	}
	denyBody, _ := io.ReadAll(denyResp.Body)
	denyResp.Body.Close()
	if strings.Contains(string(denyBody), "action='/web/deny'") {
		t.Fatalf("expected /web/deny to remove pending approval form for %s", item.ID)
	}
	if !strings.Contains(string(denyBody), "已拒绝命令") {
		t.Fatalf("expected /web/deny notice banner in:\n%s", string(denyBody))
	}

	// Kill stops the running task.
	tasks := rt.RunningTasks()
	if len(tasks) != 1 {
		t.Fatalf("expected 1 running task before kill, got %d", len(tasks))
	}
	killResp, err := client.Post(ts.URL+"/web/kill", "application/x-www-form-urlencoded", strings.NewReader("task_id="+tasks[0].ID))
	if err != nil {
		t.Fatal(err)
	}
	killBody, _ := io.ReadAll(killResp.Body)
	killResp.Body.Close()
	if len(rt.RunningTasks()) != 0 {
		t.Fatalf("expected 0 running tasks after /web/kill, got %d", len(rt.RunningTasks()))
	}
	if !strings.Contains(string(killBody), i18n.T("web.idle", nil)) {
		t.Fatalf("expected idle message after /web/kill, got:\n%s", killBody)
	}
}

func TestSecurityHeadersAndPostOnlyMutations(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	rt.SetSandbox(false)
	defer rt.KillAll()

	gate := NewGate("secret-pw", rt, false)
	mux := http.NewServeMux()
	gate.Routes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}

	loginPage, err := client.Get(ts.URL + "/web/login")
	if err != nil {
		t.Fatal(err)
	}
	loginPage.Body.Close()
	assertWebSecHeaders(t, loginPage)

	resp, err := client.Post(ts.URL+"/web/login", "application/x-www-form-urlencoded", strings.NewReader("owner_token=secret-pw"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	assertWebSecHeaders(t, resp)

	item := rt.RequestApproval("sess-csrf", "rm -rf /", "test")
	sess := rt.Session("sess-csrf")
	sleepCmd := "sleep 30"
	if goruntime.GOOS == "windows" {
		sleepCmd = "ping -n 30 127.0.0.1"
	}
	if _, runErr := runtime.RunCommand(rt, sess, sleepCmd, true, 500, false); runErr != nil {
		t.Fatal(runErr)
	}
	tasks := rt.RunningTasks()
	if len(tasks) != 1 {
		t.Fatalf("expected 1 running task, got %d", len(tasks))
	}

	for _, path := range []string{
		"/web/approve?approval_id=" + item.ID,
		"/web/deny?approval_id=" + item.ID,
		"/web/kill?task_id=" + tasks[0].ID,
	} {
		getResp, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		getResp.Body.Close()
		if getResp.StatusCode != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s status %d, want 405", path, getResp.StatusCode)
		}
	}

	if pending := rt.PendingApprovals(); len(pending) != 1 || pending[0].ID != item.ID {
		t.Fatalf("GET mutation altered pending approvals: %+v", pending)
	}
	if running := rt.RunningTasks(); len(running) != 1 {
		t.Fatalf("GET /web/kill stopped task: %+v", running)
	}
}

func TestWebAuditShowsSessionPlansAndMemory(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	rt.SetSandbox(false)
	defer rt.KillAll()

	if _, err := rt.PlanSet("sess-plan-1", "Ship <outline>", []runtime.PlanStep{
		{Title: "Explore repo", Status: "done"},
		{Title: "Write tests", Status: "in_progress", Note: "race detector"},
	}, []string{"found key entrypoint"}); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.MemorySet("sess-plan-1", "scan", []byte(`{"files":5}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.PlanSet("会话客户端一二三四五六七八九十", "UTF8 <test>", nil, nil); err != nil {
		t.Fatal(err)
	}

	gate := NewGate("secret-pw", rt, false)
	mux := http.NewServeMux()
	gate.Routes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar}
	resp, err := client.Post(ts.URL+"/web/login", "application/x-www-form-urlencoded", strings.NewReader("owner_token=secret-pw"))
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()

	htmlBody := string(body)
	if !utf8.ValidString(htmlBody) {
		t.Fatalf("/web rendered invalid UTF-8 HTML")
	}
	for _, want := range []string{"Ship &lt;outline&gt;", "[done]", "Explore repo", "[in_progress]", "race detector", "found key entrypoint", "sess-plan-1", "会话客户端一二三四五六七"} {
		if !strings.Contains(htmlBody, want) {
			t.Fatalf("/web missing %q:\n%s", want, htmlBody)
		}
	}
}

func assertWebSecHeaders(t *testing.T, resp *http.Response) {
	t.Helper()
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Fatalf("X-Frame-Options = %q", resp.Header.Get("X-Frame-Options"))
	}
	if resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q", resp.Header.Get("X-Content-Type-Options"))
	}
	if resp.Header.Get("Referrer-Policy") != "no-referrer" {
		t.Fatalf("Referrer-Policy = %q", resp.Header.Get("Referrer-Policy"))
	}
	if resp.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q", resp.Header.Get("Cache-Control"))
	}
	csp := resp.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "frame-ancestors 'none'") || !strings.Contains(csp, "form-action 'self'") {
		t.Fatalf("CSP = %q", csp)
	}
}
