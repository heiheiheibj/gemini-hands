// Package diag provides network path probing, browser proxy detection,
// inbound activity inspection, and human-readable troubleshooting advice.
package diag

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
)

const defaultProbeTimeout = 8 * time.Second

// PathResult records the outcome of probing the public URL over one network path.
type PathResult struct {
	Name     string        // "direct", "system", "env"
	Proxy    string        // resolved proxy URL or mode description
	OK       bool
	Status   int
	Duration time.Duration
	Err      string
	Note     string
}

// SystemProxy describes OS-level proxy settings (Windows registry or env fallback).
type SystemProxy struct {
	Enabled       bool
	Server        string
	Override      string
	AutoConfigURL string
	Source        string // "windows-registry" or "env"
	Err           string
}

// InboundStats summarizes recent authenticated Google/MCP inbound activity.
type InboundStats struct {
	LastBearer time.Time
	Count24h   int
	LogExists  bool
}

// Report bundles a full diagnostic run for CLI and web status rendering.
type Report struct {
	PublicURL    string
	Paths        []PathResult
	BrowserProxy string
	Inbound      InboundStats
	Advice       []string
	GeneratedAt  time.Time
}

type proxyReader interface {
	ReadSystemProxy() SystemProxy
}

// ProbePaths probes GET {publicURL}/.well-known/oauth-authorization-server
// concurrently across direct, OS system proxy, and environment proxy transports.
func ProbePaths(publicURL string) []PathResult {
	return probePathsWith(publicURL, osProxyReader{}, defaultProbeTimeout)
}

func probePathsWith(publicURL string, reader proxyReader, timeout time.Duration) []PathResult {
	base := strings.TrimRight(strings.TrimSpace(publicURL), "/")
	if base == "" {
		return []PathResult{
			{Name: "direct", Err: "no public URL configured"},
			{Name: "system", Err: "no public URL configured"},
			{Name: "env", Err: "no public URL configured"},
		}
	}
	target := base + "/.well-known/oauth-authorization-server"
	sp := reader.ReadSystemProxy()

	results := make([]PathResult, 3)
	var wg sync.WaitGroup
	wg.Add(3)

	go func() {
		defer wg.Done()
		results[0] = probeOne("direct", target, nil, "", "", timeout)
	}()

	go func() {
		defer wg.Done()
		proxyFn, proxyDesc, note := buildSystemProxyFunc(sp)
		results[1] = probeOne("system", target, proxyFn, proxyDesc, note, timeout)
	}()

	go func() {
		defer wg.Done()
		envProxyDesc := describeEnvProxy()
		results[2] = probeOne("env", target, http.ProxyFromEnvironment, envProxyDesc, "", timeout)
	}()

	wg.Wait()
	return results
}

func probeOne(name, target string, proxyFn func(*http.Request) (*url.URL, error), proxyDesc, note string, timeout time.Duration) PathResult {
	start := time.Now()
	tr := &http.Transport{
		Proxy:                 proxyFn,
		DialContext:           (&net.Dialer{Timeout: timeout}).DialContext,
		TLSHandshakeTimeout:   timeout,
		ResponseHeaderTimeout: timeout,
		DisableKeepAlives:     true,
	}
	defer tr.CloseIdleConnections()

	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return PathResult{
			Name:     name,
			Proxy:    proxyDesc,
			Note:     note,
			Duration: time.Since(start),
			Err:      err.Error(),
		}
	}
	resp, err := client.Do(req)
	dur := time.Since(start)
	if err != nil {
		return PathResult{
			Name:     name,
			Proxy:    proxyDesc,
			Note:     note,
			Duration: dur,
			Err:      err.Error(),
		}
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	ok := resp.StatusCode >= 200 && resp.StatusCode < 400
	errText := ""
	if !ok {
		errText = fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
	return PathResult{
		Name:     name,
		Proxy:    proxyDesc,
		Note:     note,
		OK:       ok,
		Status:   resp.StatusCode,
		Duration: dur,
		Err:      errText,
	}
}

func buildSystemProxyFunc(sp SystemProxy) (func(*http.Request) (*url.URL, error), string, string) {
	if sp.Err != "" {
		return nil, "direct", "系统代理读取失败，按直连参考: " + sp.Err
	}
	if sp.Enabled && strings.TrimSpace(sp.Server) != "" {
		desc := strings.TrimSpace(sp.Server)
		note := ""
		if strings.TrimSpace(sp.Override) != "" {
			note = "绕过规则: " + strings.TrimSpace(sp.Override)
		}
		fn := func(req *http.Request) (*url.URL, error) {
			if matchProxyOverride(req.URL, sp.Override) {
				return nil, nil
			}
			return parseWindowsProxyServer(sp.Server, req.URL.Scheme)
		}
		return fn, desc, note
	}
	if strings.TrimSpace(sp.AutoConfigURL) != "" {
		return nil, "PAC: " + strings.TrimSpace(sp.AutoConfigURL), "脚本代理（PAC），结果按直连参考"
	}
	return nil, "direct", ""
}

// parseWindowsProxyServer parses Windows ProxyServer values which may be either
// a bare "host:port", a full URL, or semicolon-separated scheme mappings such as
// "http=127.0.0.1:7890;https=127.0.0.1:7891;socks=127.0.0.1:7892".
func parseWindowsProxyServer(raw, targetScheme string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	targetScheme = strings.ToLower(strings.TrimSpace(targetScheme))
	if targetScheme == "" {
		targetScheme = "https"
	}

	if strings.Contains(raw, "=") {
		mapping := map[string]string{}
		for _, part := range strings.Split(raw, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			k, v, ok := strings.Cut(part, "=")
			if !ok {
				continue
			}
			mapping[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
		}
		// Prefer exact scheme, then http, then socks.
		if v, ok := mapping[targetScheme]; ok && v != "" {
			return normalizeProxyURL(v, "http")
		}
		if v, ok := mapping["http"]; ok && v != "" {
			return normalizeProxyURL(v, "http")
		}
		if v, ok := mapping["socks"]; ok && v != "" {
			return normalizeProxyURL(v, "socks5")
		}
		return nil, nil
	}
	return normalizeProxyURL(raw, "http")
}

func normalizeProxyURL(raw, defaultScheme string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if !strings.Contains(raw, "://") {
		raw = defaultScheme + "://" + raw
	}
	return url.Parse(raw)
}

// matchProxyOverride evaluates Windows ProxyOverride semicolon-separated patterns
// such as "*.ts.net;localhost;127.*;<local>".
func matchProxyOverride(u *url.URL, override string) bool {
	if u == nil || strings.TrimSpace(override) == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return false
	}
	for _, entry := range strings.Split(override, ";") {
		pattern := strings.ToLower(strings.TrimSpace(entry))
		if pattern == "" {
			continue
		}
		if pattern == "<local>" {
			if !strings.Contains(host, ".") || host == "localhost" {
				return true
			}
			continue
		}
		// Strip optional scheme or port from pattern (e.g. "https://*.ts.net" or "*.ts.net:443").
		if idx := strings.Index(pattern, "://"); idx >= 0 {
			pattern = pattern[idx+3:]
		}
		if idx := strings.IndexByte(pattern, '/'); idx >= 0 {
			pattern = pattern[:idx]
		}
		if colon := strings.LastIndexByte(pattern, ':'); colon >= 0 && !strings.Contains(pattern, "]") {
			pattern = pattern[:colon]
		}
		if wildcardMatch(pattern, host) {
			return true
		}
	}
	return false
}

func wildcardMatch(pattern, s string) bool {
	if pattern == "*" {
		return true
	}
	if !strings.Contains(pattern, "*") {
		return pattern == s
	}
	parts := strings.Split(pattern, "*")
	if !strings.HasPrefix(s, parts[0]) {
		return false
	}
	s = s[len(parts[0]):]
	for i := 1; i < len(parts)-1; i++ {
		idx := strings.Index(s, parts[i])
		if idx < 0 {
			return false
		}
		s = s[idx+len(parts[i]):]
	}
	return strings.HasSuffix(s, parts[len(parts)-1])
}

func describeEnvProxy() string {
	for _, key := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return key + "=" + v
		}
	}
	return "direct (no env proxy)"
}

// BrowserProxy returns a human-readable conclusion describing which network
// path a local browser (Chrome/Edge) will most likely take.
func BrowserProxy() string {
	return browserProxyWith(osProxyReader{})
}

func browserProxyWith(reader proxyReader) string {
	sp := reader.ReadSystemProxy()
	if sp.Err != "" {
		return "无法读取系统代理（" + sp.Err + "），请检查浏览器代理设置"
	}
	if sp.Source == "windows-registry" {
		if sp.Enabled && strings.TrimSpace(sp.Server) != "" {
			msg := "浏览器大概率走 Windows 系统代理：" + strings.TrimSpace(sp.Server)
			if strings.TrimSpace(sp.Override) != "" {
				msg += "（绕过：" + strings.TrimSpace(sp.Override) + "）"
			}
			return msg
		}
		if strings.TrimSpace(sp.AutoConfigURL) != "" {
			return "浏览器大概率走 PAC 脚本代理：" + strings.TrimSpace(sp.AutoConfigURL)
		}
		return "浏览器大概率直连（Windows 系统代理未开启）"
	}
	if sp.Enabled && strings.TrimSpace(sp.Server) != "" {
		return "浏览器/系统代理（环境变量）：" + strings.TrimSpace(sp.Server)
	}
	return "未检测到系统/环境变量代理，大概率直连"
}

// InboundActivity inspects requests.log and requests.log.1 in config.Dir()
// and returns the latest auth=bearer timestamp and 24-hour count.
func InboundActivity() (last time.Time, count24h int, err error) {
	stats, err := inboundActivityFromDir(config.Dir(), time.Now())
	return stats.LastBearer, stats.Count24h, err
}

func inboundActivityFromDir(dir string, now time.Time) (InboundStats, error) {
	var stats InboundStats
	cutoff := now.Add(-24 * time.Hour)
	loc := now.Location()
	for _, name := range []string{"requests.log.1", "requests.log"} {
		p := filepath.Join(dir, name)
		f, err := os.Open(p)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return stats, err
		}
		stats.LogExists = true
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 512*1024)
		for scanner.Scan() {
			ts, ok := parseBearerLogLine(scanner.Text(), loc)
			if !ok {
				continue
			}
			if ts.After(stats.LastBearer) {
				stats.LastBearer = ts
			}
			if !ts.Before(cutoff) && !ts.After(now.Add(5*time.Minute)) {
				stats.Count24h++
			}
		}
		_ = f.Close()
	}
	return stats, nil
}

// parseBearerLogLine parses dated successful (2xx) request log lines of the form:
// [HTTP] 2026-12-23 00:45:08.053 POST /mcp -> 200 (42ms) auth=bearer
// Legacy undated lines and failed (401/403/5xx) bearer attempts are skipped.
func parseBearerLogLine(line string, loc *time.Location) (time.Time, bool) {
	if !strings.Contains(line, "auth=bearer") || !strings.Contains(line, "-> 2") {
		return time.Time{}, false
	}
	if !strings.HasPrefix(line, "[HTTP] ") {
		return time.Time{}, false
	}
	rest := strings.TrimPrefix(line, "[HTTP] ")
	fields := strings.Fields(rest)
	if len(fields) < 2 {
		return time.Time{}, false
	}
	// Try "YYYY-MM-DD HH:MM:SS.mmm" first.
	if ts, err := time.ParseInLocation("2006-01-02 15:04:05.000", fields[0]+" "+fields[1], loc); err == nil {
		return ts, true
	}
	// Try RFC3339 / RFC3339Nano as fallback.
	if ts, err := time.Parse(time.RFC3339Nano, fields[0]); err == nil {
		return ts, true
	}
	return time.Time{}, false
}

// Summarize translates probe results and inbound activity into actionable advice.
func Summarize(results []PathResult, inbound InboundStats, funnelOK bool, now time.Time) []string {
	var advice []string
	byName := map[string]PathResult{}
	for _, r := range results {
		byName[r.Name] = r
	}
	direct := byName["direct"]
	sys := byName["system"]
	env := byName["env"]

	switch {
	case !direct.OK && sys.OK:
		advice = append(advice, "CMD/直连不通、浏览器系统代理通：把 *.ts.net 加入代理直连规则，或在浏览器代理设置中放行该域名")
	case direct.OK && !sys.OK:
		advice = append(advice, "直连通、浏览器系统代理不通：检查 Windows 系统代理/VPN 是否拦截了公网地址，把 *.ts.net 加入系统代理绕过列表（ProxyOverride）")
	case !sys.OK && env.OK:
		advice = append(advice, "命令行代理（环境变量）通、浏览器系统代理不通：CMD 与浏览器走了不同网络路径，请统一代理设置或把公网域名加入系统代理绕过列表")
	case !direct.OK && !sys.OK && !env.OK:
		if funnelOK {
			advice = append(advice, "三条路径均无法访问公网地址，但本地隧道配置正常：检查 VPN/Tailscale 连通性或代理软件")
		} else {
			advice = append(advice, "三条路径均无法访问公网地址且未检测到有效隧道：检查 Tailscale Funnel / cloudflared 是否已启动")
		}
	}

	if inbound.LastBearer.IsZero() {
		advice = append(advice, "尚无 Google auth=bearer 成功调用记录：在 Gemini 中连接此 MCP 地址完成 OAuth 授权，再观察状态页")
	} else if now.Sub(inbound.LastBearer) > 2*time.Hour {
		advice = append(advice, fmt.Sprintf("Google 已超过 2 小时未成功调用（上次：%s），去 Gemini 里重连并观察状态页",
			inbound.LastBearer.Format("2006-01-02 15:04:05")))
	}

	if len(advice) == 0 {
		advice = append(advice, "公网可达且 Google 入站调用活跃，链路健康")
	}
	return advice
}

// Run executes a full diagnostic pass for publicURL.
func Run(publicURL string, funnelOK bool) Report {
	now := time.Now()
	paths := ProbePaths(publicURL)
	bp := BrowserProxy()
	inbound, _ := inboundActivityFromDir(config.Dir(), now)
	advice := Summarize(paths, inbound, funnelOK, now)
	return Report{
		PublicURL:    publicURL,
		Paths:        paths,
		BrowserProxy: bp,
		Inbound:      inbound,
		Advice:       advice,
		GeneratedAt:  now,
	}
}

// Healthy reports whether at least one outbound path succeeded.
func (r Report) Healthy() bool {
	for _, p := range r.Paths {
		if p.OK {
			return true
		}
	}
	return false
}

// FormatReport renders a Report for CLI output.
func FormatReport(r Report) string {
	var b strings.Builder
	b.WriteString("=== 网络诊断 (doctor --net) ===\n")
	if r.PublicURL != "" {
		fmt.Fprintf(&b, "公网探测地址: %s/.well-known/oauth-authorization-server\n", strings.TrimRight(r.PublicURL, "/"))
	} else {
		b.WriteString("公网探测地址: (未配置)\n")
	}
	for _, p := range r.Paths {
		status := "FAIL"
		if p.OK {
			status = "OK"
		}
		detail := ""
		if p.Status > 0 {
			detail = fmt.Sprintf("HTTP %d", p.Status)
		} else if p.Err != "" {
			detail = p.Err
		}
		line := fmt.Sprintf("  [%-6s] %-4s %-10s (%dms)", p.Name, status, detail, p.Duration.Milliseconds())
		if p.Proxy != "" && p.Proxy != "direct" {
			line += " proxy=" + p.Proxy
		}
		if p.Note != "" {
			line += " [" + p.Note + "]"
		}
		b.WriteString(line + "\n")
	}
	fmt.Fprintf(&b, "浏览器路径: %s\n", r.BrowserProxy)
	if !r.Inbound.LastBearer.IsZero() {
		fmt.Fprintf(&b, "Google 入站活动: 最近 auth=bearer %s (24h 内 %d 次)\n",
			r.Inbound.LastBearer.Format("2006-01-02 15:04:05"), r.Inbound.Count24h)
	} else {
		b.WriteString("Google 入站活动: 暂无 auth=bearer 记录\n")
	}
	b.WriteString("诊断建议:\n")
	for _, a := range r.Advice {
		b.WriteString("  - " + a + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}
