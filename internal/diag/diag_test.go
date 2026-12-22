package diag

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeProxyReader struct {
	sp SystemProxy
}

func (f fakeProxyReader) ReadSystemProxy() SystemProxy { return f.sp }

func TestProbePathsConcurrentAndHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/oauth-authorization-server" {
			http.NotFound(w, r)
			return
		}
		time.Sleep(80 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"issuer":"http://example"}`))
	}))
	defer srv.Close()

	// Clear env proxies so env transport reaches httptest directly.
	t.Setenv("HTTP_PROXY", "")
	t.Setenv("HTTPS_PROXY", "")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("http_proxy", "")
	t.Setenv("https_proxy", "")
	t.Setenv("all_proxy", "")

	start := time.Now()
	results := probePathsWith(srv.URL, fakeProxyReader{sp: SystemProxy{Source: "windows-registry"}}, 2*time.Second)
	elapsed := time.Since(start)
	if len(results) != 3 {
		t.Fatalf("got %d results, want 3", len(results))
	}
	for _, r := range results {
		if !r.OK || r.Status != 200 {
			t.Errorf("path %s failed: %+v", r.Name, r)
		}
	}
	// Concurrent execution should finish well under 3 * 80ms + overhead.
	if elapsed > 600*time.Millisecond {
		t.Errorf("probe took too long (%v), expected concurrent execution", elapsed)
	}
}

func TestParseWindowsProxyServerAndOverride(t *testing.T) {
	u, err := parseWindowsProxyServer("127.0.0.1:7890", "https")
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7890" {
		t.Fatalf("bare proxy got (%v, %v)", u, err)
	}

	u, err = parseWindowsProxyServer("http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892", "https")
	if err != nil || u == nil || u.String() != "http://127.0.0.1:7891" {
		t.Fatalf("multi-proto https got (%v, %v)", u, err)
	}

	u, err = parseWindowsProxyServer("socks=127.0.0.1:1080", "https")
	if err != nil || u == nil || u.String() != "socks5://127.0.0.1:1080" {
		t.Fatalf("socks fallback got (%v, %v)", u, err)
	}

	target, _ := url.Parse("https://mybox.tail123.ts.net/.well-known/oauth-authorization-server")
	if !matchProxyOverride(target, "localhost;*.ts.net;<local>") {
		t.Fatalf("expected *.ts.net override to match %s", target)
	}
	if matchProxyOverride(target, "localhost;*.example.com;<local>") {
		t.Fatalf("unexpected override match for %s", target)
	}
	localURL, _ := url.Parse("http://intranet/mcp")
	if !matchProxyOverride(localURL, "<local>") {
		t.Fatalf("expected <local> to match %s", localURL)
	}
}

func TestSystemProxyOverrideBypassesBrokenProxy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Configure a broken proxy, but include 127.0.0.1 in ProxyOverride.
	sp := SystemProxy{
		Enabled:  true,
		Server:   "127.0.0.1:1",
		Override: "127.0.0.1;*.ts.net;<local>",
		Source:   "windows-registry",
	}
	results := probePathsWith(srv.URL, fakeProxyReader{sp: sp}, 1*time.Second)
	if !results[1].OK {
		t.Fatalf("expected system path to bypass broken proxy via ProxyOverride, got %+v", results[1])
	}
}

func TestBrowserProxyConclusions(t *testing.T) {
	got := browserProxyWith(fakeProxyReader{sp: SystemProxy{
		Enabled:  true,
		Server:   "127.0.0.1:7890",
		Override: "*.ts.net",
		Source:   "windows-registry",
	}})
	if !strings.Contains(got, "127.0.0.1:7890") || !strings.Contains(got, "*.ts.net") {
		t.Fatalf("unexpected browser proxy text: %q", got)
	}

	pac := browserProxyWith(fakeProxyReader{sp: SystemProxy{
		AutoConfigURL: "http://127.0.0.1/proxy.pac",
		Source:        "windows-registry",
	}})
	if !strings.Contains(pac, "PAC") {
		t.Fatalf("expected PAC mention, got %q", pac)
	}
}

func TestInboundActivityDatedAndLegacyTolerance(t *testing.T) {
	dir := t.TempDir()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)
	log1 := strings.Join([]string{
		"[HTTP] 2026-12-21 09:00:00.000 POST /mcp -> 200 (10ms) auth=bearer", // > 24h ago
		"[HTTP] 2026-12-22 12:00:00.000 POST /mcp -> 200 (10ms) auth=bearer", // within 24h
		"[HTTP] 00:45:08.053 POST /mcp -> 200 (10ms) auth=bearer",            // legacy undated -> skip
	}, "\n") + "\n"
	log0 := strings.Join([]string{
		"[HTTP] 2026-12-23 09:30:00.123 POST /mcp -> 200 (12ms) auth=bearer",
		"[HTTP] 2026-12-23 09:32:00.000 POST /mcp -> 401 (1ms) auth=bearer", // expired bearer -> must NOT count
		"[HTTP] 2026-12-23 09:35:00.000 HEAD /mcp -> 401 (1ms) auth=none",
	}, "\n") + "\n"

	if err := os.WriteFile(filepath.Join(dir, "requests.log.1"), []byte(log1), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "requests.log"), []byte(log0), 0o600); err != nil {
		t.Fatal(err)
	}

	stats, err := inboundActivityFromDir(dir, now)
	if err != nil {
		t.Fatal(err)
	}
	if !stats.LogExists {
		t.Fatal("expected LogExists=true")
	}
	if stats.Count24h != 2 {
		t.Fatalf("Count24h=%d, want 2", stats.Count24h)
	}
	wantLast := time.Date(2026, 12, 23, 9, 30, 0, 123000000, time.Local)
	if !stats.LastBearer.Equal(wantLast) {
		t.Fatalf("LastBearer=%v, want %v", stats.LastBearer, wantLast)
	}
}

func TestSummarizeBranches(t *testing.T) {
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.Local)

	// Direct fail, system ok
	adv := Summarize([]PathResult{
		{Name: "direct", OK: false},
		{Name: "system", OK: true},
		{Name: "env", OK: false},
	}, InboundStats{LastBearer: now.Add(-10 * time.Minute), Count24h: 3}, true, now)
	if len(adv) == 0 || !strings.Contains(adv[0], "*.ts.net") {
		t.Fatalf("expected *.ts.net advice, got %v", adv)
	}

	// All fail + funnel ok + stale inbound
	adv2 := Summarize([]PathResult{
		{Name: "direct", OK: false},
		{Name: "system", OK: false},
		{Name: "env", OK: false},
	}, InboundStats{LastBearer: now.Add(-3 * time.Hour), Count24h: 1}, true, now)
	joined := strings.Join(adv2, "\n")
	if !strings.Contains(joined, "VPN/Tailscale") || !strings.Contains(joined, "2 小时") {
		t.Fatalf("unexpected advice: %v", adv2)
	}
}
