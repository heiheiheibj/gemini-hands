package web

import (
	"context"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/diag"
	"github.com/luckfu/gemini-hands/internal/upgrade"
	"github.com/luckfu/gemini-hands/internal/version"
)

const (
	diagCacheTTL   = 60 * time.Second
	updateCacheTTL = 5 * time.Minute
)

// RequestEntry is a summarized HTTP request displayed on /web/status.
type RequestEntry struct {
	Time   time.Time
	Method string
	Path   string
	Status int
	DurMs  int64
	Auth   string
}

// OAuthStats is a secret-free summary of OAuth state displayed on /web/status.
type OAuthStats struct {
	ClientCount  int
	LastIssuedAt time.Time
}

// TunnelEvent is a Tailscale/tunnel watchdog event displayed on /web/status.
type TunnelEvent struct {
	Time   time.Time
	Kind   string
	Detail string
}

// ConsoleOptions supplies live server metadata and callbacks to /web/status and /web/config.
type ConsoleOptions struct {
	Version        string
	Connect        string
	ListenHost     string
	ListenPort     int
	PublicBaseURL  string
	MCPURL         string
	Workspace      string
	Workspaces     []string
	Language       string
	HoldMs         int
	AuditPath      string
	RecentRequests func(limit int) []RequestEntry
	LastBearer     func() time.Time
	OAuthStats     func() OAuthStats
	RunDiag        func() diag.Report
	CheckUpdate    func() (upgrade.ReleaseInfo, error)
	TunnelHealthy  func() bool
	TunnelEvents   func(limit int) []TunnelEvent
	OnStop         func()
	OnRestart      func()
}

func (g *Gate) consoleSnapshot() ConsoleOptions {
	g.mu.Lock()
	defer g.mu.Unlock()
	opt := g.console
	if opt.Version == "" {
		opt.Version = version.Version
	}
	if opt.Connect == "" {
		opt.Connect = "local"
	}
	if opt.Workspace == "" && g.rt != nil {
		opt.Workspace = g.rt.Workspace
		opt.Workspaces = append([]string(nil), g.rt.Workspaces...)
	}
	return opt
}

func (g *Gate) navHTML(active string) string {
	item := func(href, label string) string {
		style := "margin-right:16px;text-decoration:none;color:#1565c0;padding:4px 8px;border-radius:4px"
		if href == active {
			style = "margin-right:16px;text-decoration:none;color:#fff;background:#1565c0;padding:4px 8px;border-radius:4px;font-weight:bold"
		}
		return "<a href='" + href + "' style='" + style + "'>" + html.EscapeString(label) + "</a>"
	}
	badge := ""
	if g.configDiffersFromDisk() {
		badge = "<span style='margin-left:auto;padding:3px 8px;border-radius:4px;background:#fff3cd;border:1px solid #ffca2c;color:#664d03;font-size:12px'>配置已修改，重启后生效</span>"
	}
	return "<nav style='display:flex;align-items:center;padding:8px 12px;margin-bottom:16px;background:#f5f7fa;border:1px solid #dde3ea;border-radius:6px'>" +
		item("/web", "审批与调用") +
		item("/web/status", "运行状态与诊断") +
		item("/web/config", "可视化配置") +
		badge + "</nav>"
}

func (g *Gate) statusPage(w http.ResponseWriter, r *http.Request) {
	setWebSecurityHeaders(w)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !g.allow(r) {
		redirectToLogin(w, r)
		return
	}
	opt := g.consoleSnapshot()

	var oauthLine string
	if opt.OAuthStats != nil {
		st := opt.OAuthStats()
		issued := "暂无"
		if !st.LastIssuedAt.IsZero() {
			issued = st.LastIssuedAt.Format("2006-01-02 15:04:05")
		}
		oauthLine = fmt.Sprintf("已注册客户端 %d 个 · 最近签发 token：%s", st.ClientCount, issued)
	} else {
		oauthLine = "本地模式（未启用 OAuth）"
	}

	var lastBearer time.Time
	if opt.LastBearer != nil {
		lastBearer = opt.LastBearer()
	}
	fileLast, count24h, _ := diag.InboundActivity()
	if fileLast.After(lastBearer) {
		lastBearer = fileLast
	}
	inboundText := "暂无 Google auth=bearer 调用记录"
	if !lastBearer.IsZero() {
		inboundText = fmt.Sprintf("最近一次 auth=bearer：%s（24h 日志统计 %d 次）",
			lastBearer.Format("2006-01-02 15:04:05"), count24h)
	}

	workspaces := []string{}
	if opt.Workspace != "" {
		workspaces = append(workspaces, opt.Workspace)
	}
	workspaces = append(workspaces, opt.Workspaces...)
	wsText := "(未配置)"
	if len(workspaces) > 0 {
		wsText = strings.Join(workspaces, " , ")
	}
	mcpURL := opt.MCPURL
	if mcpURL == "" {
		if opt.PublicBaseURL != "" {
			mcpURL = strings.TrimRight(opt.PublicBaseURL, "/") + "/mcp"
		} else if opt.ListenPort > 0 {
			mcpURL = fmt.Sprintf("http://127.0.0.1:%d/mcp", opt.ListenPort)
		}
	}

	// Render cached diag report if within 60s.
	g.diagMu.Lock()
	var cached *diag.Report
	if g.diagCached != nil && time.Since(g.diagAt) <= diagCacheTTL {
		cp := *g.diagCached
		cached = &cp
	}
	g.diagMu.Unlock()

	var diagHTML strings.Builder
	diagHTML.WriteString("<section style='margin:16px 0;padding:12px;border:1px solid #ddd;border-radius:6px'>")
	diagHTML.WriteString("<div style='display:flex;align-items:center;justify-content:space-between'><h2 style='margin:0'>网络诊断</h2>")
	diagHTML.WriteString("<form method='post' action='/web/status/run-diag' style='margin:0'><button type='submit' style='padding:6px 14px;cursor:pointer'>运行诊断</button></form></div>")
	if cached != nil {
		diagHTML.WriteString("<p style='color:#555;font-size:12px;margin:6px 0'>探测时间：" + html.EscapeString(cached.GeneratedAt.Format("2006-01-02 15:04:05")) + "（结果缓存 60 秒）</p>")
		diagHTML.WriteString("<table><tr><th>路径</th><th>结果</th><th>状态/错误</th><th>耗时</th><th>代理/备注</th></tr>")
		for _, p := range cached.Paths {
			badge := "<span style='color:#c62828;font-weight:bold'>FAIL</span>"
			if p.OK {
				badge = "<span style='color:#2e7d32;font-weight:bold'>OK</span>"
			}
			detail := p.Err
			if p.Status > 0 {
				detail = fmt.Sprintf("HTTP %d", p.Status)
			}
			note := p.Proxy
			if p.Note != "" {
				if note != "" {
					note += " · " + p.Note
				} else {
					note = p.Note
				}
			}
			diagHTML.WriteString("<tr><td><code>" + html.EscapeString(p.Name) + "</code></td><td>" + badge + "</td><td>" +
				html.EscapeString(detail) + "</td><td>" + fmt.Sprintf("%dms", p.Duration.Milliseconds()) + "</td><td>" +
				html.EscapeString(note) + "</td></tr>")
		}
		diagHTML.WriteString("</table>")
		diagHTML.WriteString("<p><strong>浏览器路径：</strong>" + html.EscapeString(cached.BrowserProxy) + "</p>")
		if len(cached.Advice) > 0 {
			diagHTML.WriteString("<ul>")
			for _, a := range cached.Advice {
				diagHTML.WriteString("<li>" + html.EscapeString(a) + "</li>")
			}
			diagHTML.WriteString("</ul>")
		}
	} else {
		diagHTML.WriteString("<p style='color:#666;margin:8px 0 0'>点击「运行诊断」并发探测直连 / Windows 系统代理 / 环境变量代理三条路径（耗时约 2–8 秒）。</p>")
	}
	diagHTML.WriteString("</section>")

	// Recent requests from memory ring buffer, filtered to core API paths by default.
	showAll := r.URL.Query().Get("all") == "1"
	refreshSec := parseRefreshParam(r.URL.Query().Get("refresh"))

	var reqRows strings.Builder
	var recent []RequestEntry
	recentAuth4xx := 0
	hiddenNoise := 0
	shownCount := 0
	if opt.RecentRequests != nil {
		recent = opt.RecentRequests(60)
	}
	for _, e := range recent {
		if strings.HasPrefix(e.Path, "/mcp") && (e.Status == http.StatusUnauthorized || e.Status == http.StatusNotFound) {
			recentAuth4xx++
		}
		if !showAll && !isCoreRequestPath(e.Path) {
			hiddenNoise++
			continue
		}
		if shownCount >= 20 {
			continue
		}
		shownCount++
		statusColor := "#2e7d32"
		if e.Status >= 400 {
			statusColor = "#c62828"
		} else if e.Status >= 300 {
			statusColor = "#ef6c00"
		}
		reqRows.WriteString("<tr><td>" + html.EscapeString(e.Time.Format("15:04:05.000")) + "</td><td><code>" +
			html.EscapeString(e.Method) + "</code></td><td><code>" + html.EscapeString(e.Path) + "</code></td><td style='color:" + statusColor + ";font-weight:bold'>" +
			fmt.Sprintf("%d", e.Status) + "</td><td>" + fmt.Sprintf("%dms", e.DurMs) + "</td><td><code>" +
			html.EscapeString(e.Auth) + "</code></td></tr>")
	}
	if reqRows.Len() == 0 {
		if !showAll && hiddenNoise > 0 {
			reqRows.WriteString(fmt.Sprintf("<tr><td colspan=6 style='color:#666'>暂无核心接口请求（已过滤 %d 条爬虫/扫描请求）。</td></tr>", hiddenNoise))
		} else {
			reqRows.WriteString("<tr><td colspan=6 style='color:#666'>暂无内存请求记录。</td></tr>")
		}
	}

	reqTitle := "最近请求（仅核心接口"
	var reqToggleLink string
	if showAll {
		reqTitle = "最近请求（全部路径）"
		reqToggleLink = "<a href='" + statusQueryURL(false, refreshSec) + "' style='font-size:13px;color:#1565c0;text-decoration:none'>隐藏爬虫/404 噪音</a>"
	} else {
		if hiddenNoise > 0 {
			reqTitle += fmt.Sprintf("，已过滤 %d 条噪音", hiddenNoise)
		}
		reqTitle += "）"
		reqToggleLink = "<a href='" + statusQueryURL(true, refreshSec) + "' style='font-size:13px;color:#1565c0;text-decoration:none'>显示全部路径</a>"
	}

	// Render cached update check status if within 5 minutes.
	g.updateMu.Lock()
	var cachedUpdate *upgrade.ReleaseInfo
	var cachedUpdateErr string
	if time.Since(g.updateAt) <= updateCacheTTL {
		if g.updateCached != nil {
			cp := *g.updateCached
			cachedUpdate = &cp
		}
		cachedUpdateErr = g.updateErr
	}
	g.updateMu.Unlock()

	var updateHTML strings.Builder
	updateHTML.WriteString(" <form method='post' action='/web/status/check-update' style='display:inline;margin-left:8px'><button type='submit' style='padding:2px 10px;font-size:12px;cursor:pointer'>检查更新</button></form>")
	if cachedUpdateErr != "" {
		updateHTML.WriteString("<div style='margin-top:4px;font-size:12px;color:#c62828'>检查更新失败：" + html.EscapeString(cachedUpdateErr) + "</div>")
	} else if cachedUpdate != nil {
		if cachedUpdate.HasUpdate {
			updateHTML.WriteString("<div style='margin-top:4px;font-size:12px;color:#664d03;background:#fff3cd;border:1px solid #ffca2c;padding:4px 8px;border-radius:4px;display:inline-block'>" +
				"发现新版本 <strong>v" + html.EscapeString(cachedUpdate.LatestVersion) + "</strong>！")
			if cachedUpdate.ReleaseURL != "" {
				updateHTML.WriteString(" <a href='" + html.EscapeString(cachedUpdate.ReleaseURL) + "' target='_blank' rel='noopener noreferrer'>查看发布页</a> ·")
			}
			updateHTML.WriteString(" 终端运行 <code>gemini-hands upgrade</code> 一键升级</div>")
		} else {
			updateHTML.WriteString("<span style='margin-left:8px;font-size:12px;color:#2e7d32'>已是最新（v" + html.EscapeString(cachedUpdate.LatestVersion) + "）</span>")
		}
	}

	metaRefresh := ""
	refreshControl := "<a href='" + statusQueryURL(showAll, 10) + "' style='font-size:13px;padding:4px 10px;border:1px solid #1565c0;border-radius:4px;color:#1565c0;text-decoration:none'>开启自动刷新 (10s)</a>"
	if refreshSec > 0 {
		metaRefresh = fmt.Sprintf("<meta http-equiv='refresh' content='%d'>", refreshSec)
		refreshControl = fmt.Sprintf("<span style='font-size:13px;color:#2e7d32;margin-right:8px'>自动刷新中（每 %d 秒）</span>", refreshSec) +
			"<a href='" + statusQueryURL(showAll, 0) + "' style='font-size:13px;padding:4px 10px;border:1px solid #c62828;border-radius:4px;color:#c62828;text-decoration:none'>停止自动刷新</a>"
	}

	// Recent failed tool calls from audit.jsonl (HTTP 200 but tool returned isError=true).
	toolErrs := diag.ReadRecentToolErrors(opt.AuditPath, 15, 0)
	var toolErrRows strings.Builder
	lastToolErr := ""
	for i, te := range toolErrs {
		if i == 0 {
			lastToolErr = te.Tool + ": " + te.Output
			if len(lastToolErr) > 120 {
				lastToolErr = lastToolErr[:120] + "…"
			}
		}
		tsLabel := te.RawTS
		if !te.Time.IsZero() {
			tsLabel = te.Time.Local().Format("01-02 15:04:05")
		}
		toolErrRows.WriteString("<tr><td style='white-space:nowrap'>" + html.EscapeString(tsLabel) + "</td><td><code>" +
			html.EscapeString(te.Tool) + "</code></td><td><pre style='margin:0;white-space:pre-wrap;word-break:break-word;max-width:300px'>" +
			html.EscapeString(te.Args) + "</pre></td><td style='color:#b71c1c'><pre style='margin:0;white-space:pre-wrap;word-break:break-word'>" +
			html.EscapeString(te.Output) + "</pre></td></tr>")
	}
	if toolErrRows.Len() == 0 {
		toolErrRows.WriteString("<tr><td colspan=4 style='color:#666'>近期无失败的工具调用。</td></tr>")
	}

	// Tunnel watchdog health & recent events.
	funnelOK := true
	if opt.TunnelHealthy != nil {
		funnelOK = opt.TunnelHealthy()
	}
	var tunnelHTML strings.Builder
	if opt.Connect == "tailscale" || opt.TunnelEvents != nil {
		stateBadge := "<span style='color:#2e7d32;font-weight:bold'>健康</span>"
		if !funnelOK {
			stateBadge = "<span style='color:#c62828;font-weight:bold'>异常/断开（保活巡检会自动尝试重建）</span>"
		}
		tunnelHTML.WriteString("<section style='margin:16px 0;padding:12px;border:1px solid #ddd;border-radius:6px'>" +
			"<h2 style='margin-top:0'>隧道保活状态</h2><p style='margin:4px 0 8px'>当前状态：" + stateBadge + "</p>")
		var evs []TunnelEvent
		if opt.TunnelEvents != nil {
			evs = opt.TunnelEvents(10)
		}
		if len(evs) > 0 {
			tunnelHTML.WriteString("<table><tr><th>时间</th><th>事件</th><th>详情</th></tr>")
			for _, ev := range evs {
				tunnelHTML.WriteString("<tr><td style='white-space:nowrap'>" + html.EscapeString(ev.Time.Format("01-02 15:04:05")) +
					"</td><td><code>" + html.EscapeString(ev.Kind) + "</code></td><td>" + html.EscapeString(ev.Detail) + "</td></tr>")
			}
			tunnelHTML.WriteString("</table>")
		} else {
			tunnelHTML.WriteString("<p style='color:#666;margin:0'>启动以来未发生隧道掉线事件。</p>")
		}
		tunnelHTML.WriteString("</section>")
	}

	// Classified root-cause banner.
	pendingCount := 0
	if g.rt != nil {
		pendingCount = len(g.rt.PendingApprovals())
	}
	rc := diag.ClassifyRootCause(diag.RootCauseInput{
		ServerRunning:   true,
		Connect:         opt.Connect,
		FunnelOK:        funnelOK,
		RecentAuth4xx:   recentAuth4xx,
		Report:          cached,
		RecentToolErrs:  len(toolErrs),
		LastToolErr:     lastToolErr,
		PendingApproval: pendingCount,
	})
	rcStyle := "border:1px solid #a5d6a7;background:#edf7ed;color:#1b5e20"
	switch rc.Level {
	case "error":
		rcStyle = "border:1px solid #ef9a9a;background:#ffebee;color:#b71c1c"
	case "warn":
		rcStyle = "border:1px solid #ffca2c;background:#fff8e1;color:#664d03"
	}
	rootCauseHTML := "<div style='margin:12px 0;padding:12px 14px;border-radius:6px;" + rcStyle + "'>" +
		"<strong>连接与运行自检结论：" + html.EscapeString(rc.Title) + "</strong>" +
		"<div style='margin:4px 0'>" + html.EscapeString(rc.Summary) + "</div>" +
		"<div style='font-size:13px'><strong>建议下一步：</strong>" + html.EscapeString(rc.Action) + "</div></div>"

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8>" + metaRefresh + "<title>Gemini Hands - 运行状态</title>" +
		"<style>body{font:14px sans-serif;margin:24px;max-width:1080px}table{border-collapse:collapse;width:100%}" +
		"td,th{border-bottom:1px solid #ddd;text-align:left;vertical-align:top;padding:6px}code{background:#f3f4f6;padding:1px 4px;border-radius:3px}</style>" +
		g.navHTML("/web/status") +
		"<div style='display:flex;align-items:center;justify-content:space-between;flex-wrap:wrap;gap:8px'>" +
		"<h1 style='margin:0'>运行状态与诊断</h1><div>" + refreshControl + "</div></div>" +
		rootCauseHTML +
		"<section style='margin:16px 0;padding:12px;border:1px solid #ddd;border-radius:6px'>" +
		"<h2 style='margin-top:0'>服务信息</h2>" +
		"<table>" +
		"<tr><th style='width:160px'>版本</th><td><code>" + html.EscapeString(opt.Version) + "</code>" + updateHTML.String() + "</td></tr>" +
		"<tr><th>连接模式</th><td><code>" + html.EscapeString(opt.Connect) + "</code></td></tr>" +
		"<tr><th>MCP 地址</th><td><code>" + html.EscapeString(mcpURL) + "</code></td></tr>" +
		"<tr><th>工作目录</th><td><code>" + html.EscapeString(wsText) + "</code></td></tr>" +
		"<tr><th>OAuth 状态</th><td>" + html.EscapeString(oauthLine) + "</td></tr>" +
		"<tr><th>Google 最近活动</th><td>" + html.EscapeString(inboundText) + "</td></tr>" +
		"</table></section>" +
		tunnelHTML.String() +
		diagHTML.String() +
		"<section style='margin:16px 0;padding:12px;border:1px solid #ddd;border-radius:6px'>" +
		"<h2 style='margin-top:0'>最近失败的工具调用（audit.jsonl）</h2>" +
		"<table><tr><th>时间</th><th>工具</th><th>参数</th><th>报错详情</th></tr>" +
		toolErrRows.String() + "</table></section>" +
		"<section style='margin:16px 0;padding:12px;border:1px solid #ddd;border-radius:6px'>" +
		"<div style='display:flex;align-items:center;justify-content:space-between;margin-bottom:8px'>" +
		"<h2 style='margin:0'>" + html.EscapeString(reqTitle) + "</h2>" + reqToggleLink + "</div>" +
		"<table><tr><th>时间</th><th>方法</th><th>路径</th><th>状态</th><th>耗时</th><th>认证</th></tr>" +
		reqRows.String() + "</table></section>"))
}

func isCoreRequestPath(p string) bool {
	for _, prefix := range []string{"/mcp", "/token", "/authorize", "/oauth", "/register", "/web", "/healthz", "/.well-known/"} {
		if strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func parseRefreshParam(raw string) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n <= 0 {
		return 0
	}
	switch n {
	case 5, 10, 30, 60:
		return n
	default:
		if n < 5 {
			return 5
		}
		if n > 60 {
			return 60
		}
		return n
	}
}

func statusQueryURL(all bool, refreshSec int) string {
	var parts []string
	if all {
		parts = append(parts, "all=1")
	}
	if refreshSec > 0 {
		parts = append(parts, fmt.Sprintf("refresh=%d", refreshSec))
	}
	if len(parts) == 0 {
		return "/web/status"
	}
	return "/web/status?" + strings.Join(parts, "&")
}

func (g *Gate) checkUpdate(w http.ResponseWriter, r *http.Request) {
	setWebSecurityHeaders(w)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !g.allow(r) {
		redirectToLogin(w, r)
		return
	}
	if !g.csrfOK(r) {
		http.Error(w, "forbidden: cross-origin request", http.StatusForbidden)
		return
	}

	g.updateRunMu.Lock()
	defer g.updateRunMu.Unlock()

	opt := g.consoleSnapshot()
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()

	var (
		info upgrade.ReleaseInfo
		err  error
	)
	if opt.CheckUpdate != nil {
		info, err = opt.CheckUpdate()
	} else {
		info, err = upgrade.CheckLatest(ctx, "", version.Version)
	}

	g.updateMu.Lock()
	if err != nil {
		g.updateCached = nil
		g.updateErr = err.Error()
	} else {
		g.updateCached = &info
		g.updateErr = ""
	}
	g.updateAt = time.Now()
	g.updateMu.Unlock()

	http.Redirect(w, r, "/web/status", http.StatusSeeOther)
}

func (g *Gate) runDiag(w http.ResponseWriter, r *http.Request) {
	setWebSecurityHeaders(w)
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !g.allow(r) {
		redirectToLogin(w, r)
		return
	}
	if !g.csrfOK(r) {
		http.Error(w, "forbidden: cross-origin request", http.StatusForbidden)
		return
	}

	// Serialize diagnostic runs with diagRunMu without holding diagMu during
	// the network probe so concurrent GET /web/status renders never block.
	g.diagRunMu.Lock()
	defer g.diagRunMu.Unlock()

	g.diagMu.Lock()
	fresh := g.diagCached != nil && time.Since(g.diagAt) <= diagCacheTTL
	g.diagMu.Unlock()
	if fresh {
		http.Redirect(w, r, "/web/status", http.StatusSeeOther)
		return
	}

	opt := g.consoleSnapshot()
	var rep diag.Report
	if opt.RunDiag != nil {
		rep = opt.RunDiag()
	} else {
		pub := opt.PublicBaseURL
		if pub == "" {
			if cfg, err := config.Load(); err == nil {
				pub = cfg.PublicBaseURL
			}
		}
		rep = diag.Run(pub, pub != "")
	}

	g.diagMu.Lock()
	g.diagCached = &rep
	g.diagAt = time.Now()
	g.diagMu.Unlock()

	http.Redirect(w, r, "/web/status", http.StatusSeeOther)
}
