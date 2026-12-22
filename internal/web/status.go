package web

import (
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/internal/config"
	"github.com/luckfu/gemini-hands/internal/diag"
	"github.com/luckfu/gemini-hands/internal/version"
)

const diagCacheTTL = 60 * time.Second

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
	RecentRequests func(limit int) []RequestEntry
	LastBearer     func() time.Time
	OAuthStats     func() OAuthStats
	RunDiag        func() diag.Report
	OnStop         func()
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

	// Recent 20 requests from memory ring buffer.
	var reqRows strings.Builder
	var recent []RequestEntry
	if opt.RecentRequests != nil {
		recent = opt.RecentRequests(20)
	}
	for _, e := range recent {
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
		reqRows.WriteString("<tr><td colspan=6 style='color:#666'>暂无内存请求记录。</td></tr>")
	}

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Gemini Hands - 运行状态</title>" +
		"<style>body{font:14px sans-serif;margin:24px;max-width:1080px}table{border-collapse:collapse;width:100%}" +
		"td,th{border-bottom:1px solid #ddd;text-align:left;vertical-align:top;padding:6px}code{background:#f3f4f6;padding:1px 4px;border-radius:3px}</style>" +
		g.navHTML("/web/status") +
		"<h1>运行状态与诊断</h1>" +
		"<section style='margin:16px 0;padding:12px;border:1px solid #ddd;border-radius:6px'>" +
		"<h2 style='margin-top:0'>服务信息</h2>" +
		"<table>" +
		"<tr><th style='width:160px'>版本</th><td><code>" + html.EscapeString(opt.Version) + "</code></td></tr>" +
		"<tr><th>连接模式</th><td><code>" + html.EscapeString(opt.Connect) + "</code></td></tr>" +
		"<tr><th>MCP 地址</th><td><code>" + html.EscapeString(mcpURL) + "</code></td></tr>" +
		"<tr><th>工作目录</th><td><code>" + html.EscapeString(wsText) + "</code></td></tr>" +
		"<tr><th>OAuth 状态</th><td>" + html.EscapeString(oauthLine) + "</td></tr>" +
		"<tr><th>Google 最近活动</th><td>" + html.EscapeString(inboundText) + "</td></tr>" +
		"</table></section>" +
		diagHTML.String() +
		"<section style='margin:16px 0;padding:12px;border:1px solid #ddd;border-radius:6px'>" +
		"<h2 style='margin-top:0'>最近 20 条请求（内存缓冲）</h2>" +
		"<table><tr><th>时间</th><th>方法</th><th>路径</th><th>状态</th><th>耗时</th><th>认证</th></tr>" +
		reqRows.String() + "</table></section>"))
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
