package web

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/luckfu/gemini-hands/internal/runtime"
	"github.com/luckfu/gemini-hands/internal/upgrade"
)

func TestStatusNoiseFilterAutoRefreshAndCheckUpdate(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	gate := NewGate("owner-pw", rt, false)
	gate.ConfigureConsole(ConsoleOptions{
		Version: "0.1.13",
		Connect: "tailscale",
		RecentRequests: func(limit int) []RequestEntry {
			now := time.Now()
			return []RequestEntry{
				{Time: now, Method: "POST", Path: "/mcp", Status: 200, DurMs: 12, Auth: "bearer"},
				{Time: now, Method: "GET", Path: "/wp-login.php", Status: 404, DurMs: 1, Auth: "none"},
				{Time: now, Method: "GET", Path: "/.env", Status: 404, DurMs: 1, Auth: "none"},
			}
		},
		CheckUpdate: func() (upgrade.ReleaseInfo, error) {
			return upgrade.ReleaseInfo{
				Repo:           "heiheiheibj/gemini-hands",
				Source:         "branch:main",
				CurrentVersion: "0.1.13",
				LatestVersion:  "0.1.14",
				HasUpdate:      true,
				ReleaseURL:     "https://github.com/heiheiheibj/gemini-hands/tree/main",
			}, nil
		},
	})

	mux := http.NewServeMux()
	gate.Routes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()

	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar}
	resp, err := client.Post(ts.URL+"/web/login", "application/x-www-form-urlencoded", strings.NewReader("owner_token=owner-pw"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// 1. Default /web/status hides scanner 404s and shows core /mcp only.
	getBody := func(path string) string {
		t.Helper()
		r, err := client.Get(ts.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return string(b)
	}

	bodyDefault := getBody("/web/status")
	if !strings.Contains(bodyDefault, "/mcp") {
		t.Fatalf("expected /mcp in default status page")
	}
	if strings.Contains(bodyDefault, "/wp-login.php") || strings.Contains(bodyDefault, "/.env") {
		t.Fatalf("expected scanner paths to be filtered out by default")
	}
	if !strings.Contains(bodyDefault, "已过滤 2 条噪音") {
		t.Fatalf("expected filtered noise count in status page")
	}

	// 2. ?all=1&refresh=10 shows all paths and emits zero-JS meta refresh.
	bodyAll := getBody("/web/status?all=1&refresh=10")
	if !strings.Contains(bodyAll, "/wp-login.php") || !strings.Contains(bodyAll, "<meta http-equiv='refresh' content='10'>") {
		t.Fatalf("expected all paths and meta refresh in ?all=1&refresh=10")
	}

	// 3. POST /web/status/check-update populates update banner.
	postReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/web/status/check-update", nil)
	postReq.Header.Set("Origin", ts.URL)
	updResp, err := client.Do(postReq)
	if err != nil {
		t.Fatal(err)
	}
	updBody, _ := io.ReadAll(updResp.Body)
	updResp.Body.Close()
	if !strings.Contains(string(updBody), "v0.1.14") || !strings.Contains(string(updBody), "gemini-hands upgrade") {
		t.Fatalf("expected update notice for v0.1.14, got:\n%s", string(updBody))
	}
}
